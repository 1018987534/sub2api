package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/releasecontrol"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"
)

const (
	UpstreamModelSyncEnabledKey  = "upstream_model_sync_enabled"
	UpstreamModelSyncSnapshotKey = "upstream_model_sync"
	upstreamModelSyncInterval    = 30 * time.Minute
	upstreamModelSyncBatchSize   = 20
)

var ErrModelSyncChanged = infraerrors.Conflict("UPSTREAM_MODEL_SYNC_CHANGED", "账号配置已变化，请刷新后重试模型同步")

type UpstreamModelSyncSnapshot struct {
	Status           string                  `json:"status"`
	LastAttemptAt    time.Time               `json:"last_attempt_at"`
	LastSuccessAt    *time.Time              `json:"last_success_at,omitempty"`
	NextSyncAt       time.Time               `json:"next_sync_at"`
	ModelCount       int                     `json:"model_count"`
	Added            int                     `json:"added"`
	Removed          int                     `json:"removed"`
	Error            string                  `json:"error,omitempty"`
	InferenceCatalog *OpenAIInferenceCatalog `json:"inference_catalog,omitempty"`
	ScheduledCatalog *OpenAIInferenceCatalog `json:"scheduled_catalog,omitempty"`
}

type AccountModelSyncRepository interface {
	ListDueModelSyncAccounts(context.Context, time.Time, int) ([]int64, error)
	ApplyModelSync(context.Context, *Account, map[string]string, *UpstreamModelSyncSnapshot) (bool, error)
}

func SupportsAutomaticModelSync(a *Account) bool {
	if a == nil || a.Type != AccountTypeAPIKey {
		return false
	}
	switch a.Platform {
	case PlatformOpenAI, PlatformAnthropic, PlatformGemini, PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepseek, PlatformMiniMax:
		return true
	}
	return false
}

// Linked supplier accounts opt in by default. An explicit false always wins.
func AutomaticModelSyncEnabled(a *Account) bool {
	if !SupportsAutomaticModelSync(a) {
		return false
	}
	if value, exists := a.Extra[UpstreamModelSyncEnabledKey]; exists {
		enabled, _ := value.(bool)
		return enabled
	}
	value, _ := a.Extra["manual_supplier_id"].(string)
	return strings.TrimSpace(value) != ""
}

func automaticModelAliases(a *Account) map[string]string {
	aliases := make(map[string]string)
	if a != nil {
		for from, to := range stringMappingFromRaw(a.Credentials["model_mapping"]) {
			if from != to {
				aliases[from] = to
			}
		}
	}
	return aliases
}

// NormalizeAutomaticModelState removes old generated mappings while preserving
// the managed GPT directory. Other automatic platforms remain stateless.
// It runs at explicit account writes, never while listing models.
func NormalizeAutomaticModelState(a *Account) {
	if !AutomaticModelSyncEnabled(a) {
		return
	}
	aliases := automaticModelAliases(a)
	a.Credentials = maps.Clone(a.Credentials)
	delete(a.Credentials, "model_mapping")
	if len(aliases) > 0 {
		a.Credentials["model_mapping"] = aliases
	}
	a.Extra = maps.Clone(a.Extra)
	if !ScheduledOpenAIModelSyncEnabled(a) {
		delete(a.Extra, UpstreamModelSyncSnapshotKey)
	}
	delete(a.Extra, "allowed_models")
}

func modelSyncSnapshot(a *Account) UpstreamModelSyncSnapshot {
	var snapshot UpstreamModelSyncSnapshot
	if a != nil {
		body, _ := json.Marshal(a.Extra[UpstreamModelSyncSnapshotKey])
		_ = json.Unmarshal(body, &snapshot)
	}
	return snapshot
}

// Refresh identity entries exactly; preserve explicit aliases and remappings.
func followedModelMapping(a *Account, models []string) (map[string]string, int, int) {
	previous := make(map[string]string)
	switch raw := a.Credentials["model_mapping"].(type) {
	case map[string]any:
		for from, target := range raw {
			if to, ok := target.(string); ok {
				previous[from] = to
			}
		}
	case map[string]string:
		for from, to := range raw {
			previous[from] = to
		}
	}
	next := make(map[string]string, len(models)+len(previous))
	for from, to := range previous {
		if from != to {
			next[from] = to
		}
	}
	for _, model := range models {
		model = strings.TrimSpace(model)
		if model != "" && !strings.Contains(model, "*") {
			if _, exists := next[model]; !exists {
				next[model] = model
			}
		}
	}
	added, removed := 0, 0
	for from := range next {
		if _, ok := previous[from]; !ok {
			added++
		}
	}
	for from := range previous {
		if _, ok := next[from]; !ok {
			removed++
		}
	}
	return next, added, removed
}

type AccountModelSyncService struct {
	accounts           AccountRepository
	store              AccountModelSyncRepository
	fetch              func(context.Context, *Account) (models []string, inferenceCatalog []string, err error)
	ctx                context.Context
	cancel             context.CancelFunc
	start              sync.Once
	wg                 sync.WaitGroup
	cycle              sync.Mutex
	flights            singleflight.Group
	fetchSlots         chan struct{}
	invalidateCatalogs func()
}

func NewAccountModelSyncService(accounts AccountRepository, test *AccountTestService) *AccountModelSyncService {
	ctx, cancel := context.WithCancel(context.Background())
	store, _ := accounts.(AccountModelSyncRepository)
	s := &AccountModelSyncService{accounts: accounts, store: store, ctx: ctx, cancel: cancel, fetchSlots: make(chan struct{}, 4)}
	if test != nil {
		s.fetch = func(ctx context.Context, a *Account) ([]string, []string, error) {
			models, body, err := test.fetchUpstreamModelList(ctx, a)
			if err == nil && openAIInferenceCatalogBinding(a) != "" {
				return models, verifiedOpenAIInferenceCatalogModels(body), nil
			}
			return models, nil, err
		}
	}
	return s
}

func ProvideAccountModelSyncService(accounts AccountRepository, test *AccountTestService, cfg *config.Config, gateway *GatewayService, openAI *OpenAIGatewayService, gemini *GeminiMessagesCompatService, batchImages *BatchImagePublicService) *AccountModelSyncService {
	s := NewAccountModelSyncService(accounts, test)
	// The active control plane owns periodic GPT discovery. Candidates defer
	// the poller until promotion, preserving smooth-release ownership.
	gateway.SetAccountModelSyncService(s)
	openAI.SetAccountModelSyncService(s)
	gemini.SetAccountModelSyncService(s)
	batchImages.SetAccountModelSyncService(s)
	s.invalidateCatalogs = func() { gateway.InvalidateAvailableModelsCache(nil, "") }
	if controlPlaneEnabled(cfg) {
		releasecontrol.Start("AccountModelSync", s.Start)
	}
	return s
}

func (s *AccountModelSyncService) Start() {
	s.start.Do(func() {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				if err := s.RunDue(s.ctx); err != nil && s.ctx.Err() == nil {
					slog.Warn("automatic model sync cycle failed")
				}
				select {
				case <-s.ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
	})
}

func (s *AccountModelSyncService) Stop() {
	if s == nil {
		return
	}
	s.cancel()
	s.wg.Wait()
}

func (s *AccountModelSyncService) RunDue(ctx context.Context) error {
	if s.store == nil || !s.cycle.TryLock() {
		return nil
	}
	defer s.cycle.Unlock()
	ids, err := s.store.ListDueModelSyncAccounts(ctx, time.Now().UTC(), upstreamModelSyncBatchSize)
	if err != nil {
		return err
	}
	var group errgroup.Group
	group.SetLimit(4)
	for _, id := range ids {
		group.Go(func() error {
			_, err := s.Sync(ctx, id, true)
			if err != nil && ctx.Err() == nil {
				slog.Warn("automatic model sync failed", "account_id", id)
			}
			return nil
		})
	}
	return group.Wait()
}

func (s *AccountModelSyncService) SetEnabled(ctx context.Context, id int64, enabled bool) error {
	account, err := s.accounts.GetByID(ctx, id)
	if err != nil {
		return err
	}
	if !SupportsAutomaticModelSync(account) {
		return infraerrors.BadRequest("UPSTREAM_MODEL_SYNC_UNSUPPORTED", "此账号不支持自动同步上游模型")
	}
	if store, ok := s.accounts.(interface {
		SetAutomaticModelSyncEnabled(context.Context, int64, bool) error
	}); ok {
		return store.SetAutomaticModelSyncEnabled(ctx, id, enabled)
	}
	return s.accounts.UpdateExtra(ctx, id, map[string]any{UpstreamModelSyncEnabledKey: enabled})
}

// Both manual and periodic writes use the same identity-checked persistence.
func (s *AccountModelSyncService) Sync(ctx context.Context, id int64, automatic bool) (*UpstreamModelSyncSnapshot, error) {
	if s == nil || s.store == nil || s.fetch == nil {
		return nil, infraerrors.ServiceUnavailable("UPSTREAM_MODEL_SYNC_UNAVAILABLE", "模型同步服务不可用")
	}
	if automatic {
		account, err := s.accounts.GetByID(ctx, id)
		if err != nil {
			return nil, err
		}
		if !AutomaticModelSyncEnabled(account) {
			return nil, ErrModelSyncChanged
		}
		if ScheduledOpenAIModelSyncEnabled(account) {
			return s.syncScheduledOpenAI(ctx, id)
		}
		requestCtx, cancel := context.WithTimeout(ctx, liveModelListingTimeout)
		defer cancel()
		models, err := s.discoverForListing(requestCtx, account)
		if err != nil {
			return nil, infraerrors.New(502, "UPSTREAM_MODEL_SYNC_FAILED", "获取上游模型失败")
		}
		now := time.Now().UTC()
		return &UpstreamModelSyncSnapshot{Status: "ok", LastAttemptAt: now, LastSuccessAt: &now, ModelCount: len(models)}, nil
	}
	mode := strconv.FormatBool(automatic)
	value, err, _ := s.flights.Do(strconv.FormatInt(id, 10)+":"+mode, func() (any, error) {
		account, err := s.accounts.GetByID(ctx, id)
		if err != nil {
			return nil, err
		}
		if !SupportsAutomaticModelSync(account) {
			return nil, infraerrors.BadRequest("UPSTREAM_MODEL_SYNC_UNSUPPORTED", "此账号不支持自动同步上游模型")
		}
		if ScheduledOpenAIModelSyncEnabled(account) {
			return s.syncScheduledOpenAI(ctx, id)
		}
		if AutomaticModelSyncEnabled(account) {
			return nil, infraerrors.BadRequest("UPSTREAM_MODEL_SYNC_LIVE", "请先关闭自动跟随，再保存本地模型白名单")
		}
		requestCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if automatic && s.fetchSlots != nil {
			select {
			case s.fetchSlots <- struct{}{}:
				defer func() { <-s.fetchSlots }()
			case <-requestCtx.Done():
				return nil, requestCtx.Err()
			}
		}
		models, catalog, fetchErr := s.fetch(requestCtx, account)
		validModels := make([]string, 0, len(models))
		for _, model := range models {
			model = strings.TrimSpace(model)
			if model != "" && !strings.Contains(model, "*") {
				validModels = append(validModels, model)
			}
		}
		models = validModels
		snapshot := modelSyncSnapshot(account)
		snapshot.InferenceCatalog = nil
		now := time.Now().UTC().Truncate(time.Second)
		snapshot.LastAttemptAt, snapshot.NextSyncAt = now, now.Add(upstreamModelSyncInterval)
		snapshot.Status, snapshot.Error = "ok", ""
		var mapping map[string]string
		if fetchErr == nil {
			mapping, snapshot.Added, snapshot.Removed = followedModelMapping(account, models)
			if len(models) == 0 || len(mapping) == 0 {
				fetchErr = newUpstreamModelSyncUpstreamError("上游没有返回有效模型，已保留原配置", nil)
			}
		}
		if fetchErr != nil {
			snapshot.Status, snapshot.Error = "failed", "获取上游模型失败，已保留原配置"
			var upstreamErr *UpstreamModelSyncError
			if errors.As(fetchErr, &upstreamErr) {
				snapshot.Error = upstreamErr.SafeMessage()
			}
			snapshot.Added, snapshot.Removed = 0, 0
			mapping = nil
		} else {
			snapshot.LastSuccessAt, snapshot.ModelCount = &now, len(mapping)
			if binding := openAIInferenceCatalogBinding(account); binding != "" && len(catalog) != 0 {
				snapshot.InferenceCatalog = &OpenAIInferenceCatalog{Binding: binding, Models: catalog}
			}
		}
		applied, err := s.store.ApplyModelSync(ctx, account, mapping, &snapshot)
		if err != nil {
			return nil, err
		}
		if !applied {
			return nil, ErrModelSyncChanged
		}
		if mapping != nil && s.invalidateCatalogs != nil {
			s.invalidateCatalogs()
		}
		if fetchErr != nil {
			return &snapshot, infraerrors.New(502, "UPSTREAM_MODEL_SYNC_FAILED", snapshot.Error)
		}
		return &snapshot, nil
	})
	if err != nil {
		return nil, err
	}
	return value.(*UpstreamModelSyncSnapshot), nil
}

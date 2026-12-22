package service

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/releasecontrol"
)

const GroupAutoDisableFailureThreshold = 3
const groupAutoDisablePollInterval = 10 * time.Second

type GroupAutoDisableCheck struct {
	Group       *Group
	Accounts    []Account
	LeaseUntil  time.Time
	PoolVersion string
}

type GroupAutoDisableRepository interface {
	ClaimAutoDisableChecks(context.Context, int64) ([]GroupAutoDisableCheck, error)
	RecordAutoDisableCheck(context.Context, GroupAutoDisableCheck, *bool) ([]int64, error)
}

type GroupAutoDisableProber interface {
	ProbeGroupAccount(context.Context, *Group, *Account) (bool, error)
}

// This is only the admission filter. A schedulable account must ALSO pass a
// real upstream request before a round is considered successful.
func GroupHasUsableAccount(group *Group, accounts []Account) bool {
	if group == nil || group.Platform == PlatformComposite {
		return false
	}
	for i := range accounts {
		a := &accounts[i]
		if !a.IsSchedulable() {
			continue
		}
		if a.Platform != group.Platform && !((group.Platform == PlatformAnthropic || group.Platform == PlatformGemini) && a.IsMixedSchedulingEnabled()) {
			continue
		}
		if group.RequireOAuthOnly && groupSupportsOAuthOnlyFilter(group.Platform) && a.Type == AccountTypeAPIKey {
			continue
		}
		if group.RequirePrivacySet && groupSupportsOAuthOnlyFilter(group.Platform) && !a.IsPrivacySet() {
			continue
		}
		return true
	}
	return false
}

func applyGroupAutoDisableChanges(ctx context.Context, ids []int64, invalidator APIKeyAuthCacheInvalidator) {
	for _, id := range ids {
		if invalidator != nil {
			invalidator.InvalidateAuthCacheByGroupID(ctx, id)
		}
		slog.Info("group_auto_disabled", "group_id", id, "reason", "three_failed_upstream_probe_rounds")
	}
}

type groupAutoDisableAccountProber struct{ tests *AccountTestService }

func (p *groupAutoDisableAccountProber) ProbeGroupAccount(ctx context.Context, g *Group, a *Account) (bool, error) {
	if p.tests == nil {
		return false, errors.New("availability prober unavailable")
	}
	// Prefer explicit group models and existing account mappings, never create
	// image/video/audio tasks for an automatic availability check.
	var candidates []string
	if g.DefaultMappedModel != "" {
		candidates = append(candidates, g.DefaultMappedModel)
	}
	if g.ModelAllowlist.Enabled {
		candidates = append(candidates, g.ModelAllowlist.Models...)
	}
	var mapped []string
	for model := range modelListingMapping(a) {
		mapped = append(mapped, model)
	}
	sort.Strings(mapped)
	candidates = append(candidates, mapped...)
	// Only unmanaged, unmapped adaptive accounts need request-local discovery.
	if a.Type == AccountTypeAPIKey && !AutomaticModelSyncEnabled(a) && len(candidates) == 0 && a.RoutesProtocolByInbound() {
		if p.tests.accountRepo != nil {
			full, err := p.tests.accountRepo.GetByID(ctx, a.ID)
			if err == nil && full != nil {
				catalogCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				models, _, err := p.tests.fetchUpstreamModelList(catalogCtx, full)
				cancel()
				if err == nil {
					sort.Strings(models)
					candidates = append(candidates, models...)
				}
			}
		}
	}
	candidates = append(candidates, a.providerDefaultTestModel())
	switch a.Platform {
	case PlatformDeepseek:
		candidates = append(candidates, deepseekServableModels...)
	case PlatformOpenAI:
		candidates = append(candidates, openai.DefaultTestModel)
	case PlatformGemini:
		candidates = append(candidates, geminiDefaultTestModel(a))
	case PlatformGrok:
		candidates = append(candidates, grokDefaultResponsesModel)
	case PlatformAntigravity:
		candidates = append(candidates, defaultAntigravityTestModel)
	case PlatformAnthropic:
		candidates = append(candidates, claude.DefaultTestModel)
	}
	if a.IsOllamaCloud() {
		candidates = append(candidates, ollamaCloudOutboundModelNames(a)...)
	}
	seen := map[string]bool{}
	attempts := 0
	for _, model := range candidates {
		model = strings.TrimSpace(model)
		lower := strings.ToLower(model + " " + a.GetMappedModel(model))
		if model == "" || seen[model] || strings.ContainsAny(model, "*?") {
			continue
		}
		seen[model] = true
		if model != "" && (!a.IsModelSupported(model) || (a.Platform == PlatformDeepseek && DeepSeekToolModel(strings.TrimPrefix(model, "deepseek-")) == model)) {
			continue
		}
		if strings.Contains(lower, "image") || strings.Contains(lower, "video") || strings.Contains(lower, "audio") || strings.Contains(lower, "embedding") || strings.Contains(lower, "realtime") || strings.Contains(lower, "tts") || strings.Contains(lower, "stt") {
			continue
		}
		if g.ModelAllowlist.Enabled && (model == "" || !g.ModelAllowlist.Allows(model)) {
			continue
		}
		attempts++
		result, err := p.tests.RunAvailabilityProbe(ctx, a.ID, model)
		if err != nil {
			return false, err
		}
		if result != nil && result.Status == "success" && strings.TrimSpace(result.ResponseText) != "" {
			return true, nil
		}
		if ctx.Err() != nil {
			// RunAvailabilityProbe already reached the upstream. Its timeout is
			// a failed observation; RunOnce separately rejects parent shutdown.
			return false, nil
		}
		if attempts >= 3 {
			break
		}
	}
	if attempts == 0 {
		return false, errors.New("no safe text model available for group availability probe")
	}
	return false, nil
}

type GroupAutoDisableService struct {
	repo             GroupAutoDisableRepository
	prober           GroupAutoDisableProber
	invalidator      APIKeyAuthCacheInvalidator
	ctx              context.Context
	cancel           context.CancelFunc
	mu               sync.Mutex
	wg               sync.WaitGroup
	started, stopped bool
}

func NewGroupAutoDisableService(repo GroupAutoDisableRepository, prober GroupAutoDisableProber, invalidator APIKeyAuthCacheInvalidator) *GroupAutoDisableService {
	ctx, cancel := context.WithCancel(context.Background())
	return &GroupAutoDisableService{repo: repo, prober: prober, invalidator: invalidator, ctx: ctx, cancel: cancel}
}

func ProvideGroupAutoDisableService(repo GroupRepository, tests *AccountTestService, invalidator APIKeyAuthCacheInvalidator, cfg *config.Config) *GroupAutoDisableService {
	writer, _ := repo.(GroupAutoDisableRepository)
	s := NewGroupAutoDisableService(writer, &groupAutoDisableAccountProber{tests: tests}, invalidator)
	if controlPlaneEnabled(cfg) {
		releasecontrol.Start("GroupAutoDisable", s.Start)
	}
	return s
}

func (s *GroupAutoDisableService) RunOnce(ctx context.Context) error {
	if s == nil || s.repo == nil {
		return nil
	}
	if s.prober == nil {
		return errors.New("group availability requires a real upstream prober")
	}
	checks, err := s.repo.ClaimAutoDisableChecks(ctx, 0)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	errs := make(chan error, len(checks))
	for _, check := range checks {
		wg.Add(1)
		go func(check GroupAutoDisableCheck) {
			defer wg.Done()
			usable := false
			uncertain := false
			for i := range check.Accounts {
				a := &check.Accounts[i]
				if !GroupHasUsableAccount(check.Group, []Account{*a}) {
					continue
				}
				if ctx.Err() != nil {
					errs <- ctx.Err()
					return
				}
				probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
				ok, err := s.prober.ProbeGroupAccount(probeCtx, check.Group, a)
				cancel()
				if err != nil {
					uncertain = true
					continue
				}
				if ok {
					usable = true
					break
				}
			}
			if ctx.Err() != nil {
				errs <- ctx.Err()
				return
			}
			var observation *bool
			if usable || !uncertain {
				observation = &usable
			}
			ids, err := s.repo.RecordAutoDisableCheck(ctx, check, observation)
			if err != nil {
				errs <- err
				return
			}
			applyGroupAutoDisableChanges(ctx, ids, s.invalidator)
			if uncertain && !usable {
				slog.Warn("group_auto_disable_probe_inconclusive", "group_id", check.Group.ID)
			}
		}(check)
	}
	wg.Wait()
	close(errs)
	var all []error
	for err := range errs {
		all = append(all, err)
	}
	return errors.Join(all...)
}

func (s *GroupAutoDisableService) Start() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.stopped {
		return
	}
	s.started = true
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(groupAutoDisablePollInterval)
		defer ticker.Stop()
		for {
			ctx, cancel := context.WithTimeout(s.ctx, 4*time.Minute)
			if err := s.RunOnce(ctx); err != nil && s.ctx.Err() == nil {
				slog.Warn("group_auto_disable_check_failed", "error", err)
			}
			cancel()
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}
func (s *GroupAutoDisableService) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.stopped = true
	s.cancel()
	s.mu.Unlock()
	s.wg.Wait()
}

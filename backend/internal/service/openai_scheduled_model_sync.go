package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const openAIScheduledModelSyncInterval = 5 * time.Minute

type openAIModelSupportCapabilityKey struct{}

// Some compatibility endpoints apply ordinary aliases even on a passthrough
// account. Keep group diagnosis and selection aligned with their Forward path.
func WithOpenAIModelSupportCapability(ctx context.Context, capability OpenAIEndpointCapability) context.Context {
	if capability == "" {
		return ctx
	}
	return context.WithValue(ctx, openAIModelSupportCapabilityKey{}, capability)
}

func openAIModelSupportCapability(ctx context.Context) OpenAIEndpointCapability {
	if ctx == nil {
		return ""
	}
	capability, _ := ctx.Value(openAIModelSupportCapabilityKey{}).(OpenAIEndpointCapability)
	return capability
}

// GPT API-key accounts use one saved directory for dispatch and group fallback.
// Other platforms keep live discovery without a persisted model list.
func ScheduledOpenAIModelSyncEnabled(a *Account) bool {
	return a != nil && a.IsOpenAIApiKey() && AutomaticModelSyncEnabled(a)
}

func openAIScheduledModelBinding(a *Account) string {
	if !ScheduledOpenAIModelSyncEnabled(a) {
		return ""
	}
	key, base := a.GetOpenAIProtocolAPIKey(), a.GetOpenAIFormatBaseURL()
	if key == "" || base == "" {
		return ""
	}
	identity, _ := json.Marshal([]any{a.ID, a.Platform, key, base, a.ProxyID, a.Credentials[credKeyHeaderOverrideEnabled], a.Credentials[credKeyHeaderOverrides]})
	digest := sha256.Sum256(identity)
	return hex.EncodeToString(digest[:])
}

func (a *Account) ScheduledOpenAIModelIDs() []string {
	binding := openAIScheduledModelBinding(a)
	if binding == "" {
		return nil
	}
	snapshot := modelSyncSnapshot(a)
	if snapshot.LastSuccessAt == nil || snapshot.ScheduledCatalog == nil || snapshot.ScheduledCatalog.Binding != binding {
		return nil
	}
	// Failed refreshes retain the last success. A changed key, address or proxy
	// must never reuse a directory fetched using the previous route.
	return snapshot.ScheduledCatalog.Models
}

func scheduledOpenAIModelMapping(a *Account) map[string]string {
	mapping := make(map[string]string)
	for _, model := range a.ScheduledOpenAIModelIDs() {
		mapping[model] = model
	}
	for from, to := range automaticModelAliases(a) {
		mapping[from] = to
	}
	return mapping
}

func scheduledOpenAIRequestModelSupported(a *Account, model string, compact bool) bool {
	return scheduledOpenAIRequestModelSupportedForCapability(a, model, compact, "")
}

func scheduledOpenAIRequestModelSupportedForCapability(a *Account, model string, compact bool, capability OpenAIEndpointCapability) bool {
	if strings.TrimSpace(model) == "" {
		return false
	}
	// Passthrough ignores ordinary account aliases. Match the actual outbound
	// model, including compact-only mappings, rather than a leftover alias key.
	outbound := resolveOpenAIAccountUpstreamModelForRequest(a, model, compact)
	if capability == OpenAIEndpointCapabilityChatCompletions || capability == OpenAIEndpointCapabilityAlphaSearch {
		outbound = normalizeOpenAIModelForUpstream(a, resolveOpenAIForwardModel(a, model, ""))
	}
	for _, supported := range a.ScheduledOpenAIModelIDs() {
		if outbound == supported {
			return true
		}
	}
	return false
}

func scheduledOpenAIListingMapping(a *Account) map[string]string {
	mapping := scheduledOpenAIModelMapping(a)
	for model := range mapping {
		if !scheduledOpenAIRequestModelSupported(a, model, false) {
			delete(mapping, model)
		}
	}
	return mapping
}

func (s *AccountModelSyncService) syncScheduledOpenAI(ctx context.Context, id int64) (*UpstreamModelSyncSnapshot, error) {
	value, err, _ := s.flights.Do("scheduled-gpt:"+strconv.FormatInt(id, 10), func() (any, error) {
		account, err := s.accounts.GetByID(ctx, id)
		if err != nil {
			return nil, err
		}
		if !ScheduledOpenAIModelSyncEnabled(account) {
			return nil, ErrModelSyncChanged
		}
		requestCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if s.fetchSlots != nil {
			select {
			case s.fetchSlots <- struct{}{}:
				defer func() { <-s.fetchSlots }()
			case <-requestCtx.Done():
				return nil, requestCtx.Err()
			}
		}
		models, _, fetchErr := s.fetch(requestCtx, account)
		set := make(map[string]struct{}, len(models))
		for _, model := range models {
			model = strings.TrimSpace(model)
			if model != "" && !strings.ContainsAny(model, "*?") {
				set[model] = struct{}{}
			}
		}
		if fetchErr == nil && (len(set) == 0 || len(set) > 4096 || openAIScheduledModelBinding(account) == "") {
			fetchErr = infraerrors.BadRequest("UPSTREAM_MODEL_SYNC_INVALID", "模型目录无效，已保留上次成功结果")
		}
		snapshot := modelSyncSnapshot(account)
		now := time.Now().UTC().Truncate(time.Second)
		snapshot.LastAttemptAt, snapshot.NextSyncAt = now, now.Add(openAIScheduledModelSyncInterval)
		snapshot.Status, snapshot.Error = "ok", ""
		snapshot.Added, snapshot.Removed = 0, 0
		if fetchErr != nil {
			snapshot.Status, snapshot.Error = "failed", "获取模型目录失败，已保留上次成功结果"
		} else {
			previous := make(map[string]bool)
			for _, model := range account.ScheduledOpenAIModelIDs() {
				previous[model] = true
				if _, exists := set[model]; !exists {
					snapshot.Removed++
				}
			}
			ids := make([]string, 0, len(set))
			for model := range set {
				ids = append(ids, model)
				if !previous[model] {
					snapshot.Added++
				}
			}
			sort.Strings(ids)
			snapshot.ScheduledCatalog = &OpenAIInferenceCatalog{Binding: openAIScheduledModelBinding(account), Models: ids}
			snapshot.LastSuccessAt, snapshot.ModelCount = &now, len(ids)
		}
		// Credentials and user-defined aliases are never replaced by discovery.
		applied, err := s.store.ApplyModelSync(ctx, account, nil, &snapshot)
		if err != nil {
			return nil, err
		}
		if !applied {
			return nil, ErrModelSyncChanged
		}
		if s.invalidateCatalogs != nil {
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

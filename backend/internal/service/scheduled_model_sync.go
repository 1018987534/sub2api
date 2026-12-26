package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
)

const scheduledModelSyncInterval = 5 * time.Minute

type openAIModelSupportCapabilityKey struct{}
type openAIModelRoutingCapabilityKey struct{}
type openAIModelFallbackDisabledKey struct{}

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
	if capability, _ := ctx.Value(openAIModelRoutingCapabilityKey{}).(OpenAIEndpointCapability); capability != "" {
		return capability
	}
	capability, _ := ctx.Value(openAIModelSupportCapabilityKey{}).(OpenAIEndpointCapability)
	return capability
}

// WithOpenAIModelRoutingCapability describes how the inbound model is routed
// after an account is selected. It is separate from the minimum account endpoint
// capability: plain /responses text can use a Chat-compatible account, while a
// passthrough account still sends the original Responses model unchanged.
func WithOpenAIModelRoutingCapability(ctx context.Context, capability OpenAIEndpointCapability) context.Context {
	if capability == "" {
		return ctx
	}
	return context.WithValue(ctx, openAIModelRoutingCapabilityKey{}, capability)
}

// WithOpenAIModelFallbackDisabled keeps stateful or non-text Responses routes
// on their established model contract.
func WithOpenAIModelFallbackDisabled(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	return context.WithValue(ctx, openAIModelFallbackDisabledKey{}, true)
}

func openAIModelFallbackDisabled(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	disabled, _ := ctx.Value(openAIModelFallbackDisabledKey{}).(bool)
	return disabled
}

// Bind the directory to the account and the route used by discovery/forwarding.
// Keep the original OpenAI tuple byte-for-byte so an upgrade does not cold-start GPT.
func scheduledModelBinding(a *Account) string {
	if !AutomaticModelSyncEnabled(a) || a.ID <= 0 {
		return ""
	}
	key := a.GetCredential("api_key")
	var base string
	switch a.Platform {
	case PlatformAnthropic:
		base = a.GetBaseURL()
	case PlatformGemini:
		base = a.GetGeminiBaseURL(geminicli.AIStudioBaseURL)
	case PlatformGrok:
		base = a.GetGrokBaseURL()
	default:
		base = a.GetOpenAIFormatBaseURL()
	}
	if strings.TrimSpace(key) == "" || strings.TrimSpace(base) == "" {
		return ""
	}
	route := []any{a.ID, a.Platform, key, base, a.ProxyID, a.Credentials[credKeyHeaderOverrideEnabled], a.Credentials[credKeyHeaderOverrides]}
	if a.Platform == PlatformAnthropic || a.IsMultiProtocolAPIKey() {
		route = append(route, a.GetAnthropicAPIKeyAuthScheme())
	}
	if a.IsMultiProtocolAPIKey() {
		// Adaptive accounts can change the Messages/Responses address without
		// changing the Chat endpoint used by the models request.
		route = append(route, a.GetAPIProtocol(), a.GetAccountMode(), a.GetCredential("base_url"), a.Credentials["api_base_urls"])
	}
	identity, err := json.Marshal(route)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(identity)
	return hex.EncodeToString(digest[:])
}

func (a *Account) scheduledModelIDs() []string {
	binding := scheduledModelBinding(a)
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

func scheduledModelMapping(a *Account) map[string]string {
	mapping := automaticModelAliases(a)
	for _, id := range a.scheduledModelIDs() {
		if _, exists := mapping[id]; !exists {
			mapping[id] = id
		}
	}
	return mapping
}

// Native tool requests select an endpoint, not a model field. A text alias
// cannot give an account access to a tool absent from its own directory.
func scheduledProviderTarget(a *Account, requested, mapped string, capability OpenAIEndpointCapability) string {
	switch a.Platform {
	case PlatformDeepseek:
		if requested != "" && DeepSeekToolModel(strings.TrimPrefix(requested, "deepseek-")) == requested {
			return requested
		}
		return normalizeOpenAIModelForUpstream(a, mapped)
	case PlatformGrok:
		// API-key Chat goes to raw Chat; only Responses canonicalizes text aliases.
		if (capability == "" || capability == OpenAIEndpointCapabilityResponses) && mapped != "" && !xai.IsGrokImagineModel(mapped) {
			return xai.ResolveGrokTextResponsesModelID(mapped, grokDefaultResponsesModel)
		}
	}
	return mapped
}

func scheduledRequestModelSupported(a *Account, model string, compact bool, capability OpenAIEndpointCapability) bool {
	if strings.TrimSpace(model) == "" {
		return false
	}
	var outbound string
	if a.IsOpenAIApiKey() {
		// Chat and AlphaSearch still apply normal aliases on a passthrough key.
		if capability == OpenAIEndpointCapabilityChatCompletions || capability == OpenAIEndpointCapabilityAlphaSearch {
			outbound = normalizeOpenAIModelForUpstream(a, resolveOpenAIForwardModel(a, model, ""))
		} else {
			outbound = resolveOpenAIAccountUpstreamModelForRequest(a, model, compact)
		}
	} else {
		outbound = scheduledProviderTarget(a, model, a.GetMappedModel(model), capability)
	}
	return outbound != "" && slices.Contains(a.scheduledModelIDs(), outbound)
}

// Listing must not refetch or parse the full directory once per ID. Retain
// only concrete public names whose outbound target is in the same snapshot.
func scheduledListingMapping(a *Account) map[string]string {
	ids := a.scheduledModelIDs()
	supported := make(map[string]bool, len(ids))
	listing := make(map[string]string, len(ids))
	for _, id := range ids {
		supported[id] = true
		listing[id] = id
	}
	for alias, target := range automaticModelAliases(a) {
		listing[alias] = target
	}
	for name, target := range listing {
		if a.IsOpenAIApiKey() {
			if name != target && !scheduledRequestModelSupported(a, name, false, "") {
				delete(listing, name)
			}
		} else if !supported[scheduledProviderTarget(a, name, target, "")] {
			delete(listing, name)
		}
		if strings.ContainsAny(name, "*?") || strings.TrimSpace(name) == "" {
			delete(listing, name)
		}
	}
	return listing
}

func (s *AccountModelSyncService) syncScheduledModels(ctx context.Context, id int64) (*UpstreamModelSyncSnapshot, error) {
	value, err, _ := s.flights.Do("scheduled-models:"+strconv.FormatInt(id, 10), func() (any, error) {
		account, err := s.accounts.GetByID(ctx, id)
		if err != nil {
			return nil, err
		}
		if !AutomaticModelSyncEnabled(account) {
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
		binding := scheduledModelBinding(account)
		set := make(map[string]struct{}, len(models))
		for _, model := range models {
			model = strings.TrimSpace(model)
			if model != "" && !strings.ContainsAny(model, "*?") {
				set[model] = struct{}{}
			}
		}
		if fetchErr == nil && (len(set) == 0 || len(set) > 4096 || binding == "") {
			fetchErr = infraerrors.BadRequest("UPSTREAM_MODEL_SYNC_INVALID", "模型目录无效，已保留上次成功结果")
		}
		snapshot := modelSyncSnapshot(account)
		if snapshot.ScheduledCatalog == nil || binding == "" || snapshot.ScheduledCatalog.Binding != binding {
			// Never label an old identity's success as usable after a failed refresh.
			snapshot = UpstreamModelSyncSnapshot{}
		}
		now := time.Now().UTC().Truncate(time.Second)
		snapshot.LastAttemptAt, snapshot.NextSyncAt = now, now.Add(scheduledModelSyncInterval)
		snapshot.Status, snapshot.Error = "ok", ""
		snapshot.Added, snapshot.Removed = 0, 0
		if fetchErr != nil {
			snapshot.Status, snapshot.Error = "failed", "获取模型目录失败，已保留上次成功结果"
		} else {
			previous := make(map[string]bool)
			for _, model := range account.scheduledModelIDs() {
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
			snapshot.ScheduledCatalog = &OpenAIInferenceCatalog{Binding: binding, Models: ids}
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

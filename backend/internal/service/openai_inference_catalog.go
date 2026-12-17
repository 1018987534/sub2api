package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"strconv"
	"strings"
	"time"
)

// The model-follow job already makes authenticated discovery requests. Keep its
// raw IDs separate from the merged mapping, which may contain unsent aliases.
type OpenAIInferenceCatalog struct {
	Binding string   `json:"binding"`
	Models  []string `json:"models"`
}

type SchedulerInferenceCatalog struct {
	ExpiresAt time.Time `json:"expires_at"`
	Models    []string  `json:"models"`
}

// PublicModelSyncSnapshot omits the internal catalog and credential binding.
func PublicModelSyncSnapshot(value any) any {
	switch snapshot := value.(type) {
	case map[string]any:
		public := maps.Clone(snapshot)
		delete(public, "inference_catalog")
		delete(public, "scheduled_catalog")
		return public
	case UpstreamModelSyncSnapshot:
		snapshot.InferenceCatalog = nil
		snapshot.ScheduledCatalog = nil
		return snapshot
	default:
		return nil
	}
}

func verifiedOpenAIInferenceCatalogModels(body []byte) []string {
	fields, entries, err := modelCatalogEntries(body, "data")
	if err != nil || len(entries) == 0 || len(entries) > 512 {
		return nil
	}
	// The general model picker tolerates more formats. Negative evidence must
	// come from a complete standard list, not a page or a partial error.
	if raw := string(fields["has_more"]); raw != "" && raw != "false" {
		return nil
	}
	for _, name := range []string{"error", "next", "next_page", "next_cursor", "next_page_token", "nextPageToken"} {
		if raw := string(fields[name]); raw != "" && raw != "null" && raw != `""` {
			return nil
		}
	}
	models := make([]string, 0, len(entries))
	for _, raw := range entries {
		var item struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &item) != nil || item.ID == "" || strings.TrimSpace(item.ID) != item.ID || strings.Contains(item.ID, "*") {
			return nil
		}
		models = append(models, item.ID)
	}
	return models
}

func openAIInferenceCatalogBinding(a *Account) string {
	// Evidence must describe the same account and upstream route. Restrict the
	// negative signal to model-following, unfiltered, direct Responses accounts;
	// other transport/auth configurations keep their existing behavior.
	if a == nil || !a.IsOpenAIApiKey() || !AutomaticModelSyncEnabled(a) || a.ParentAccountID != nil || a.ProxyID != nil ||
		!a.IsOpenAIPassthroughEnabled() || a.IsOpenAIPassthroughModelFilterEnabled() ||
		a.GetExtraString("openai_responses_mode") != "force_responses" || a.IsHeaderOverrideEnabled() {
		return ""
	}
	key := a.GetOpenAIProtocolAPIKey()
	base := a.GetOpenAIFormatBaseURL()
	if key == "" || base == "" || a.ID <= 0 {
		return ""
	}
	digest := sha256.Sum256([]byte(strconv.FormatInt(a.ID, 10) + "\x00" + base + "\x00" + key))
	return hex.EncodeToString(digest[:])
}

func (a *Account) freshOpenAIInferenceCatalog(now time.Time) []string {
	if a == nil || AutomaticModelSyncEnabled(a) {
		return nil
	}
	if projected := a.SchedulerInferenceCatalog; projected != nil && projected.ExpiresAt.After(now) {
		return projected.Models
	}
	if a.Extra[UpstreamModelSyncSnapshotKey] == nil {
		return nil
	}
	snapshot := modelSyncSnapshot(a)
	if snapshot.InferenceCatalog == nil || snapshot.Status != "ok" || snapshot.LastSuccessAt == nil || snapshot.LastSuccessAt.After(now) ||
		!snapshot.LastSuccessAt.Add(upstreamModelSyncInterval+2*time.Minute).After(now) {
		return nil
	}
	if binding := openAIInferenceCatalogBinding(a); binding == "" || binding != snapshot.InferenceCatalog.Binding {
		return nil
	}
	return snapshot.InferenceCatalog.Models
}

// SetSchedulerInferenceCatalog projects only verified IDs and expiry, never
// the credential binding, into the compact shared scheduler account metadata.
func (a *Account) SetSchedulerInferenceCatalog(full *Account, now time.Time) {
	a.SchedulerInferenceCatalog = nil
	models := full.freshOpenAIInferenceCatalog(now)
	if len(models) > 0 {
		snapshot := modelSyncSnapshot(full)
		if snapshot.LastSuccessAt != nil {
			a.SchedulerInferenceCatalog = &SchedulerInferenceCatalog{ExpiresAt: snapshot.LastSuccessAt.Add(upstreamModelSyncInterval + 2*time.Minute), Models: models}
		}
	}
}

func openAIInferenceModelNotListed(account *Account, upstreamModel, protocol string, now time.Time) bool {
	if protocol != "responses" || upstreamModel == "" || IsGPTImageGenerationModel(upstreamModel) {
		return false
	}
	models := account.freshOpenAIInferenceCatalog(now)
	if len(models) == 0 {
		return false // An empty, unavailable or expired directory is not negative evidence.
	}
	// Automatic following makes this complete, credential-bound directory the
	// account's current model set. Passthrough ignores the local mapping, so
	// an absent actual model is inapplicable even without a leftover alias.
	// A listed model remains eligible: discovery alone does not prove
	// that its protocol or a particular inference request will succeed.
	for _, model := range models {
		// A case variant is positive evidence of model availability.
		if strings.EqualFold(model, upstreamModel) {
			return false
		}
	}
	return true
}

func (a *Account) HasFreshOpenAIInferenceCatalog(now time.Time) bool {
	return len(a.freshOpenAIInferenceCatalog(now)) > 0
}

func openAIRequestModelNotListed(account *Account, model string, requireCompact bool, capability OpenAIEndpointCapability) bool {
	if account == nil || (capability != "" && capability != OpenAIEndpointCapabilityResponses && capability != OpenAIEndpointCapabilityChatCompletions) ||
		(account.Extra[UpstreamModelSyncSnapshotKey] == nil && account.SchedulerInferenceCatalog == nil) {
		return false
	}
	upstreamModel := resolveOpenAIAccountUpstreamModelForRequest(account, model, requireCompact)
	if capability == OpenAIEndpointCapabilityChatCompletions {
		// Chat/Messages converted to Responses apply the mapping before Forward;
		// the raw Responses passthrough resolution above intentionally does not.
		upstreamModel = normalizeOpenAIModelForUpstream(account, resolveOpenAIForwardModel(account, model, ""))
	}
	return openAIInferenceModelNotListed(account, upstreamModel, inferenceProtocol(account, string(capability)), time.Now())
}

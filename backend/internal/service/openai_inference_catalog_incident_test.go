package service

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// These credential-free fixtures retain the observed directory, mapping,
// actual Responses model, error body and pre-existing incident dimensions.
func TestInferenceCatalogCapturedIncidentReplay(t *testing.T) {
	var inputs []struct {
		AccountID     int64           `json:"account_id"`
		Model         string          `json:"model"`
		BaseURL       string          `json:"base_url"`
		Mapping       map[string]any  `json:"mapping"`
		Catalog       json.RawMessage `json:"catalog"`
		Error         json.RawMessage `json:"error"`
		FailureStreak int             `json:"failure_streak"`
		WantAbsent    bool            `json:"want_absent"`
	}
	fixture := os.Getenv("INFERENCE_CATALOG_INCIDENT_FIXTURE")
	if fixture == "" {
		fixture = "testdata/inference_catalog_incidents.json"
	}
	raw, err := os.ReadFile(fixture)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &inputs))
	require.Len(t, inputs, 2)
	for _, input := range inputs {
		t.Run(fmt.Sprint(input.AccountID), func(t *testing.T) {
			now := time.Now()
			account := &Account{ID: input.AccountID, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{"api_key": "fixture-key", "base_url": input.BaseURL, "model_mapping": input.Mapping},
				Extra:       map[string]any{"openai_passthrough": true, "openai_responses_mode": "force_responses", UpstreamModelSyncEnabledKey: true}}
			models := verifiedOpenAIInferenceCatalogModels(input.Catalog)
			require.NotEmpty(t, models)
			account.Extra[UpstreamModelSyncSnapshotKey] = UpstreamModelSyncSnapshot{Status: "ok", LastSuccessAt: &now, ScheduledCatalog: &OpenAIInferenceCatalog{Binding: openAIScheduledModelBinding(account), Models: models}}
			gateway := &OpenAIGatewayService{}
			scheduler := &defaultOpenAIAccountScheduler{service: gateway}
			compatible, reason := scheduler.isAccountRequestCompatibleReason(context.Background(), account, OpenAIAccountScheduleRequest{RequestedModel: input.Model, RequiredCapability: OpenAIEndpointCapabilityResponses})
			require.Equal(t, !input.WantAbsent, compatible, "scheduled GPT dispatch must follow the captured directory: "+reason)
			require.NotEqual(t, "upstream_model_not_listed", reason)
		})
	}
}

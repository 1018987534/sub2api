package intelligence

import (
	"context"
	"encoding/json"
	"testing"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
	"github.com/stretchr/testify/require"
)

func mergedReferenceFixture() *lmfpd.Analysis {
	a := calibratedFixture()
	a.Prediction = "gpt-6-astra"
	a.Results[0].Model = "gpt-6-astra"
	a.Results[1].Model = "gpt-6.3-astra"
	return a
}

func TestDubiasMergedReferenceVerdict(t *testing.T) {
	for _, model := range []string{"gpt-6.1-sol", " gpt-6.1-sol ", "gpt-6-astra"} {
		t.Run(model, func(t *testing.T) {
			status, reason := DubiasVerdict(model, mergedReferenceFixture())
			require.Equal(t, "normal", status)
			require.Equal(t, "fingerprint_match", reason)
		})
	}
	for _, model := range []string{"gpt-6.1", "gpt-6.1-sol-latest", "gpt-6.1-sol-high", "GPT-6.1-SOL", "gpt-6-astra/6.1-sol", ""} {
		status, reason := DubiasVerdict(model, mergedReferenceFixture())
		require.Equal(t, "error", status, model)
		require.Equal(t, "model_not_in_reference", reason, model)
	}
	a := mergedReferenceFixture()
	a.Prediction = "gpt-6.3-astra"
	a.Results[0].Model, a.Results[1].Model = a.Results[1].Model, a.Results[0].Model
	status, reason := DubiasVerdict("gpt-6.1-sol", a)
	require.Equal(t, "degraded", status)
	require.Equal(t, "fingerprint_mismatch", reason)
}

func TestDubiasMergedReferenceRetainsEvidenceRequirements(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*lmfpd.Analysis)
		reason string
	}{
		{"two samples", func(a *lmfpd.Analysis) { a.UsedOutputs = 2 }, "insufficient_evidence"},
		{"unscorable", func(a *lmfpd.Analysis) { a.Decision = "unscorable" }, "insufficient_evidence"},
		{"below probability threshold", func(a *lmfpd.Analysis) { p := .89; a.Probability = &p }, "low_confidence"},
		{"below margin threshold", func(a *lmfpd.Analysis) { p := .79; a.Results[1].Probability = &p }, "low_confidence"},
		{"uncalibrated", func(a *lmfpd.Analysis) { a.ProbabilityStatus = "unavailable" }, "uncalibrated"},
		{"missing reference class", func(a *lmfpd.Analysis) { a.Results[0].Model = "unrelated-model" }, "model_not_in_reference"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := mergedReferenceFixture()
			tc.mutate(a)
			status, reason := DubiasVerdict("gpt-6.1-sol", a)
			require.Equal(t, "error", status)
			require.Equal(t, tc.reason, reason)
		})
	}
}

func TestDubiasMergedReferenceIsPinnedAndKeepsRequestModel(t *testing.T) {
	var bank struct {
		Models []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"models"`
	}
	require.NoError(t, json.Unmarshal(dubiasBank, &bank))
	covered := false
	for _, m := range bank.Models {
		if m.ID == "gpt-6-astra" {
			covered = true
			require.Equal(t, "gpt-6-astra/6.1-sol", m.DisplayName)
		}
	}
	require.True(t, covered)
	require.Contains(t, DubiasModels(), "gpt-6.1-sol")
	for _, protocol := range []string{"responses", "chat_completions", "messages"} {
		c := DefaultConfig(1)
		c.Model, c.Protocol = "gpt-6.1-sol", protocol
		_, raw, err := ProbeRequest(c)
		require.NoError(t, err)
		var request map[string]any
		require.NoError(t, json.Unmarshal(raw, &request))
		require.Equal(t, c.Model, request["model"])
	}
}

type mergedReferenceScorer struct{}

func (mergedReferenceScorer) BuiltAt() string { return "fixture" }
func (mergedReferenceScorer) Analyze([]lmfpd.Output, bool) (*lmfpd.Analysis, error) {
	a := mergedReferenceFixture()
	a.Decision, a.UsedOutputs, a.ProbabilityStatus = "partial", 1, "unavailable"
	a.Probability, a.ProbabilityScope, a.Calibration = nil, nil, nil
	a.Diagnostics = []lmfpd.Diagnostic{{Index: 0, Accepted: true}}
	for i := range a.Results {
		a.Results[i].Probability = nil
	}
	return a, nil
}

func TestDubiasMergedReferenceRoundPreservesConfiguredModel(t *testing.T) {
	c := DefaultConfig(1)
	c.Model = "gpt-6.1-sol"
	calls := 0
	r := RunDubias(context.Background(), c, func(_ context.Context, actual Config, record *Record) (string, error) {
		calls++
		require.Equal(t, c.Model, actual.Model)
		record.AccountID = 42
		return "1,2,3", nil
	}, func(context.Context) (DubiasScorer, error) { return mergedReferenceScorer{}, nil })
	require.Equal(t, 1, calls)
	require.Equal(t, "normal", r.Status)
	require.Equal(t, c.Model, r.Fingerprint.ExpectedModel)
}

package intelligence

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"testing"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
	"github.com/stretchr/testify/require"
)

func singleSampleFixture() *lmfpd.Analysis {
	return &lmfpd.Analysis{Decision: "partial", UsedOutputs: 1, Prediction: "real-model", ProbabilityStatus: "unavailable",
		Results:     []lmfpd.AnalysisResult{{Model: "real-model", Score: 2}, {Model: "other-model", Score: 1}},
		Diagnostics: []lmfpd.Diagnostic{{Index: 0, Accepted: true, ParsedNumbers: 300, MinimumNumbers: 165}}}
}

func TestDubiasSingleSampleTopRankPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, expected, status, reason string
		mutate                         func(*lmfpd.Analysis)
	}{
		{name: "match without probabilities", expected: "real-model", status: "normal", reason: "fingerprint_match"},
		{name: "different first rank", expected: "other-model", status: "degraded", reason: "fingerprint_mismatch"},
		{name: "unknown requested model", expected: "missing", status: "error", reason: "model_not_in_reference"},
		{name: "tied scores still use first rank", expected: "other-model", status: "degraded", reason: "fingerprint_mismatch", mutate: func(a *lmfpd.Analysis) { a.Results[1].Score = 2 }},
		{name: "empty ranking", status: "error", reason: "analysis_failed", mutate: func(a *lmfpd.Analysis) { a.Results = nil }},
		{name: "inconsistent prediction", status: "error", reason: "analysis_failed", mutate: func(a *lmfpd.Analysis) { a.Prediction = "other-model" }},
		{name: "invalid numeric score", status: "error", reason: "analysis_failed", mutate: func(a *lmfpd.Analysis) { a.Results[0].Score = math.NaN() }},
		{name: "inverted ranking", status: "error", reason: "analysis_failed", mutate: func(a *lmfpd.Analysis) { a.Results[1].Score = 3 }},
		{name: "missing diagnostic", status: "error", reason: "insufficient_evidence", mutate: func(a *lmfpd.Analysis) { a.Diagnostics = nil }},
		{name: "does not accept three repeated outputs", status: "error", reason: "insufficient_evidence", mutate: func(a *lmfpd.Analysis) { a.UsedOutputs = 3; a.Decision = "scored" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := singleSampleFixture()
			if tc.mutate != nil {
				tc.mutate(a)
			}
			status, reason := DubiasSingleSampleVerdict(tc.expected, a)
			require.Equal(t, tc.status, status)
			require.Equal(t, tc.reason, reason)
		})
	}
}

func TestDubiasSingleSampleMergedAlias(t *testing.T) {
	a := singleSampleFixture()
	a.Prediction, a.Results[0].Model, a.Results[0].DisplayName = "gpt-6-astra", "gpt-6-astra", mergedDubiasName
	status, reason := DubiasSingleSampleVerdict(mergedDubiasAlias, a)
	require.Equal(t, "normal", status)
	require.Equal(t, "fingerprint_match", reason)
	a.Results = append(a.Results, lmfpd.AnalysisResult{Model: mergedDubiasAlias, Score: 0})
	status, reason = DubiasSingleSampleVerdict(mergedDubiasAlias, a)
	require.Equal(t, "degraded", status)
	require.Equal(t, "fingerprint_mismatch", reason)
}

type captureSingleScorer struct {
	t     *testing.T
	calls int
}

func (s *captureSingleScorer) BuiltAt() string { return "fixture" }
func (s *captureSingleScorer) Analyze(outputs []lmfpd.Output, strict bool) (*lmfpd.Analysis, error) {
	s.calls++
	require.False(s.t, strict)
	require.Len(s.t, outputs, 1)
	require.Equal(s.t, "original reply", outputs[0].Text)
	return singleSampleFixture(), nil
}
func TestDubiasSingleSampleIsSubmittedImmediatelyAndPromptsVary(t *testing.T) {
	prompts := map[string]bool{}
	for i := 0; i < 12; i++ {
		scorer := &captureSingleScorer{t: t}
		calls := 0
		c := DefaultConfig(1)
		c.Model = "real-model"
		result := RunDubias(context.Background(), c, func(_ context.Context, c Config, sample *Record) (string, error) {
			calls++
			prompts[c.Prompt] = true
			sample.AccountID = 9
			return "original reply", nil
		}, func(context.Context) (DubiasScorer, error) { return scorer, nil })
		require.Equal(t, 1, calls)
		require.Equal(t, 1, scorer.calls)
		require.Len(t, result.Fingerprint.Samples, 1)
		require.Equal(t, "normal", result.Status)
		require.Equal(t, 1, result.Fingerprint.SampleCount)
		require.Zero(t, result.Fingerprint.Threshold)
		require.Zero(t, result.Fingerprint.Margin)
		require.Nil(t, result.Fingerprint.Analysis.Probability)
	}
	require.Greater(t, len(prompts), 1, "prompts must not become a fixed question")
}

func TestDubiasSingleSampleOfficialRanker(t *testing.T) {
	if os.Getenv("DUBIAS_CONFORMANCE") != "1" {
		t.Skip("opt-in real reference data check")
	}
	d, err := loadPinnedDubias(context.Background())
	require.NoError(t, err)
	outputs := officialSingleOutput(t)
	a, err := d.Analyze(outputs, false)
	require.NoError(t, err)
	require.Equal(t, "partial", a.Decision)
	require.Equal(t, 1, a.UsedOutputs)
	require.Nil(t, a.Probability)
	require.Nil(t, a.Calibration)
	require.Nil(t, a.ProbabilityScope)
	for _, candidate := range a.Results {
		require.Nil(t, candidate.Probability)
	}
	status, reason := DubiasSingleSampleVerdict(a.Results[0].Model, a)
	require.Equal(t, "normal", status)
	require.Equal(t, "fingerprint_match", reason)
	status, reason = DubiasSingleSampleVerdict(a.Results[1].Model, a)
	require.Equal(t, "degraded", status)
	require.Equal(t, "fingerprint_mismatch", reason)
}

func officialSingleOutput(t *testing.T) []lmfpd.Output {
	raw, err := os.ReadFile("testdata/dubias_conformance.json")
	require.NoError(t, err)
	var suite struct {
		Cases []struct{ Outputs []lmfpd.Output }
	}
	require.NoError(t, json.Unmarshal(raw, &suite))
	require.NotEmpty(t, suite.Cases)
	return suite.Cases[0].Outputs[:1]
}

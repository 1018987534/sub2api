package intelligence

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
	"github.com/stretchr/testify/require"
)

type fixtureDubias struct{}

func (fixtureDubias) BuiltAt() string { return "fixture" }
func (fixtureDubias) Analyze(_ []lmfpd.Output, _ bool) (*lmfpd.Analysis, error) {
	return singleSampleFixture(), nil
}
func fixtureDubiasLoader(context.Context) (DubiasScorer, error) { return fixtureDubias{}, nil }
func calibratedFixture() *lmfpd.Analysis {
	p, q, scope := .97, .03, "reference-closed-set"
	return &lmfpd.Analysis{Decision: "scored", UsedOutputs: 3, Prediction: "real-model", Probability: &p, ProbabilityStatus: "reference_calibrated", ProbabilityScope: &scope, Results: []lmfpd.AnalysisResult{{Model: "real-model", Probability: &p}, {Model: "other-model", Probability: &q}}}
}
func TestDubiasVerdictBoundaries(t *testing.T) {
	a := calibratedFixture()
	status, reason := DubiasVerdict("real-model", a)
	require.Equal(t, "normal", status)
	require.Equal(t, "fingerprint_match", reason)
	status, _ = DubiasVerdict("other-model", a)
	require.Equal(t, "degraded", status)
	status, reason = DubiasVerdict("unlisted", a)
	require.Equal(t, "error", status)
	require.Equal(t, "model_not_in_reference", reason)
	for _, mutate := range []func(*lmfpd.Analysis){
		func(a *lmfpd.Analysis) { a.UsedOutputs = 2 },
		func(a *lmfpd.Analysis) { a.Decision = "not_model" },
		func(a *lmfpd.Analysis) { a.Probability = nil },
		func(a *lmfpd.Analysis) { a.ProbabilityStatus = "unavailable" },
		func(a *lmfpd.Analysis) { v := .89; a.Probability = &v },
		func(a *lmfpd.Analysis) { v := .8; a.Results[1].Probability = &v },
	} {
		a := calibratedFixture()
		mutate(a)
		status, _ := DubiasVerdict("real-model", a)
		require.Equal(t, "error", status)
	}
}
func TestDubiasSingleSampleAndFailure(t *testing.T) {
	c := DefaultConfig(1)
	c.Model = "real-model"
	count := 0
	prompts := map[string]bool{}
	r := RunDubias(context.Background(), c, func(_ context.Context, c Config, r *Record) (string, error) {
		count++
		require.NotEmpty(t, c.Prompt)
		prompts[c.Prompt] = true
		r.RequestID = "fixture"
		return "21", nil
	}, fixtureDubiasLoader)
	require.Equal(t, "normal", r.Status)
	require.Equal(t, 1, count)
	require.Len(t, prompts, 1)
	require.Empty(t, r.RequestID)
	require.Equal(t, r.Fingerprint.Detector, DecodeDubias(r.Answer).Detector)
	count = 0
	r = RunDubias(context.Background(), c, func(context.Context, Config, *Record) (string, error) { count++; return "", errors.New("secret") }, fixtureDubiasLoader)
	require.Equal(t, "error", r.Status)
	require.Equal(t, 1, count)
	require.NotContains(t, r.Answer, "secret")
	count = 0
	r = RunDubias(context.Background(), c, func(context.Context, Config, *Record) (string, error) { count++; return "", nil }, func(context.Context) (DubiasScorer, error) { return nil, errors.New("secret") })
	require.Equal(t, 0, count)
	require.Equal(t, "reference_unavailable", r.Error)
}
func TestDubiasHistoricalIsolationAndPublicRedaction(t *testing.T) {
	old := DefaultConfig(1)
	old.Detector = ""
	old.Prompt = "old"
	old.Expected = []string{"21"}
	live := old.ForExecution()
	require.Equal(t, DetectorDubias, live.Detector)
	require.Empty(t, live.Prompt)
	require.Empty(t, live.Expected)
	require.Equal(t, "old", old.Prompt)
	r := Record{Config: &live, Status: "normal", Answer: "private-request upstream-domain secret"}
	text := PublicAnswer(r)
	require.NotContains(t, text, "private-request")
	require.NotContains(t, text, "secret")
	r.Config = &old
	require.Contains(t, PublicAnswer(r), "历史")
	require.Nil(t, DecodeDubias("21"))
	require.Contains(t, DubiasModels(), "gpt-6.3-astra")
}

// This integration check uses the real pinned SDK and official conformance inputs.
// No provider API credentials, network generation or AI reviewer is involved.
func TestDubiasOfficialConformance(t *testing.T) {
	if os.Getenv("DUBIAS_CONFORMANCE") != "1" {
		t.Skip("opt-in real reference data check")
	}
	// The fixture contains exact probabilities for the bundled data, not future banks.
	d, err := loadPinnedDubias(context.Background())
	require.NoError(t, err)
	raw, err := os.ReadFile("testdata/dubias_conformance.json")
	require.NoError(t, err)
	var suite struct {
		Cases []struct {
			Name     string
			Strict   bool
			Outputs  []lmfpd.Output
			Expected lmfpd.Analysis
		}
	}
	require.NoError(t, json.Unmarshal(raw, &suite))
	for _, tc := range suite.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			a, e := d.Analyze(tc.Outputs, tc.Strict)
			require.NoError(t, e)
			require.Equal(t, tc.Expected.Decision, a.Decision)
			require.Equal(t, tc.Expected.Prediction, a.Prediction)
			require.Equal(t, tc.Expected.UsedOutputs, a.UsedOutputs)
			if tc.Expected.Probability != nil {
				require.NotNil(t, a.Probability)
				require.InDelta(t, *tc.Expected.Probability, *a.Probability, 1e-8)
			}
		})
	}
	// Three completed but unusable replies trigger the local degradation rule.
	for _, answer := range []string{"21", "<svg>pelican</svg>", "https://example.invalid/private"} {
		a, e := d.Analyze([]lmfpd.Output{{Text: answer, ExpectedCount: 300}, {Text: answer, ExpectedCount: 301}, {Text: answer, ExpectedCount: 302}}, true)
		require.NoError(t, e)
		status, reason := DubiasVerdict("gpt-6.3-astra", a)
		require.Equal(t, "degraded", status)
		require.Equal(t, "unscorable_answers", reason)
	}
	require.False(t, strings.Contains(d.BuiltAt(), "fixture"))
}

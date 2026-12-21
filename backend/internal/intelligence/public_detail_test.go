package intelligence

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
	"github.com/stretchr/testify/require"
)

func publicDetailFixture() Record {
	c := DefaultConfig(103)
	c.Model, c.Prompt = "gpt-6.1-sol", "private-config-prompt"
	c.APIKeyID, c.UpdatedBy = 99123, 99456
	p, q, scope := .999, .0005, "reference-closed-set"
	return Record{ID: 42, GroupID: c.GroupID, Status: "normal", Config: &c,
		CheckedAt: time.Date(2026, 12, 21, 9, 16, 43, 0, time.UTC), DurationMS: 96987,
		AccountID: 99876, RequestID: "private-request", Paused: true, Error: "private-error",
		Fingerprint: &DubiasResult{Detector: DetectorDubias, SDKRevision: "private-sdk", DataSHA256: "private-digest",
			BuiltAt: "2026-12-18T17:45:14.810Z", ExpectedModel: "private-expected", Reason: "fingerprint_match", Threshold: .9, Margin: .2,
			Samples: []DubiasSample{
				{AccountID: 99876, Prompt: "https://private.example/provider", Answer: "[355, 1, 23, 23]", ExpectedCount: 315, RequestID: "private-sample-request"},
				{Prompt: "private-prompt", Answer: "provider https://private.example sk-secret 23 24 25", ExpectedCount: 316},
				{Answer: "", ExpectedCount: 307, ErrorCode: "private-http-error", HTTPStatus: 429},
			},
			Analysis: &lmfpd.Analysis{Decision: "scored", UsedOutputs: 3, ProbabilityStatus: "reference_calibrated",
				ProbabilityScope: &scope, Probability: &p, Prediction: "private-class", PredictionName: "gpt-6-astra/6.1-sol",
				Results:     []lmfpd.AnalysisResult{{Model: "private-class", Probability: &p}, {DisplayName: "private-other", Probability: &q}},
				Diagnostics: []lmfpd.Diagnostic{{Index: 0, ParsedNumbers: 315, MinimumNumbers: 174, Accepted: true}, {Index: 1, ParsedNumbers: 3, MinimumNumbers: 174}},
			},
		},
	}
}

func TestNewPublicRecordDetailExposesEvidenceWithoutPrivateData(t *testing.T) {
	r := publicDetailFixture()
	d := NewPublicRecordDetail(r)
	require.Equal(t, r.Status, d.Status)
	require.Equal(t, r.CheckedAt, d.CheckedAt)
	require.Equal(t, r.DurationMS, d.DurationMS)
	require.Equal(t, "gpt-6.1-sol", d.Model)
	require.Equal(t, "responses", d.Protocol)
	f := d.Fingerprint
	require.NotNil(t, f)
	require.Equal(t, "2026-12-18T17:45:14.81Z", f.ReferenceVersion)
	require.Equal(t, .999, *f.Probability)
	require.Equal(t, .0005, *f.SecondProbability)
	require.Equal(t, .9, *f.Threshold)
	require.Equal(t, .2, *f.MinimumMargin)
	require.Equal(t, 3, *f.UsedOutputs)
	require.Len(t, f.Samples, 3)
	require.Equal(t, "355, 1, 23, 23", f.Samples[0].Answer)
	require.Equal(t, "numeric", f.Samples[0].AnswerState)
	require.Equal(t, 315, *f.Samples[0].ParsedNumbers)
	require.True(t, *f.Samples[0].Accepted)
	require.Equal(t, "withheld", f.Samples[1].AnswerState)
	require.Empty(t, f.Samples[1].Answer)
	require.False(t, *f.Samples[1].Accepted)
	require.Equal(t, "empty", f.Samples[2].AnswerState)
	require.NotEmpty(t, f.Samples[2].Message)
	encoded, err := json.Marshal(d)
	require.NoError(t, err)
	for _, private := range []string{"private", "account_id", "request_id", "http_status", "error_code", "prompt", "config", "sdk_revision", "data_sha256", "expected_model", "results", "prediction", "gpt-6-astra/6.1-sol", "sk-secret", "99876", "99123", "99456"} {
		require.NotContains(t, string(encoded), private)
	}
	// Building customer evidence must never rewrite historical verdicts or samples.
	require.Equal(t, "[355, 1, 23, 23]", r.Fingerprint.Samples[0].Answer)
	require.Equal(t, "normal", r.Status)
}

func TestNewPublicRecordDetailHandlesHistoricalAndMissingEvidence(t *testing.T) {
	r := publicDetailFixture()
	r.Status, r.Fingerprint.Reason = "error", "model_not_in_reference"
	raw, err := json.Marshal(r.Fingerprint)
	require.NoError(t, err)
	r.Answer, r.Fingerprint = string(raw), nil
	d := NewPublicRecordDetail(r)
	require.Equal(t, "error", d.Status, "do not rejudge a stored verdict")
	require.Contains(t, d.Fingerprint.Message, "参考库覆盖")
	require.Len(t, d.Fingerprint.Samples, 3)
	r.Config.Detector = ""
	require.Nil(t, NewPublicRecordDetail(r).Fingerprint, "legacy answers remain private")
	r.Config = nil
	require.Nil(t, NewPublicRecordDetail(r).Fingerprint)
	r.Config = &Config{Detector: DetectorDubias}
	r.Answer = "unstructured private answer"
	require.Nil(t, NewPublicRecordDetail(r).Fingerprint)
	require.NotContains(t, NewPublicRecordDetail(r).Answer, "private")
}

func TestNewPublicRecordDetailRejectsUnreviewedAndInvalidMetadata(t *testing.T) {
	r := publicDetailFixture()
	f := r.Fingerprint
	f.Reason, f.BuiltAt, r.Config.Protocol = "private-reason", "private-version", "private-protocol"
	f.Samples = append(f.Samples, DubiasSample{Answer: "1 2 3", ExpectedCount: 300})
	f.Samples[0].ExpectedCount = 99999
	f.Threshold, f.Margin = math.NaN(), math.Inf(1)
	f.Analysis.UsedOutputs = 99
	p, q := math.NaN(), -1.0
	f.Analysis.Probability, f.Analysis.Results[1].Probability = &p, &q
	d := NewPublicRecordDetail(r)
	require.Empty(t, d.Protocol)
	require.Empty(t, d.Fingerprint.ReferenceVersion)
	require.Nil(t, d.Fingerprint.Probability)
	require.Nil(t, d.Fingerprint.SecondProbability)
	require.Nil(t, d.Fingerprint.Threshold)
	require.Nil(t, d.Fingerprint.MinimumMargin)
	require.Nil(t, d.Fingerprint.UsedOutputs)
	require.Len(t, d.Fingerprint.Samples, 3)
	require.Zero(t, d.Fingerprint.Samples[0].ExpectedCount)
	b, err := json.Marshal(d)
	require.NoError(t, err)
	require.NotContains(t, string(b), "private")
	for _, mutate := range []func(*lmfpd.Analysis){
		func(a *lmfpd.Analysis) { a.Decision = "partial" },
		func(a *lmfpd.Analysis) { a.ProbabilityStatus = "unavailable" },
		func(a *lmfpd.Analysis) { a.ProbabilityScope = nil },
		func(a *lmfpd.Analysis) { other := "other-scope"; a.ProbabilityScope = &other },
	} {
		r = publicDetailFixture()
		mutate(r.Fingerprint.Analysis)
		require.Nil(t, NewPublicRecordDetail(r).Fingerprint.Probability)
	}
}

func TestPublicNumericAnswer(t *testing.T) {
	for _, tc := range []struct{ input, output, state string }{
		{"[1, 2, 355, 2]", "1, 2, 355, 2", "numeric"},
		{" 001；23，355\n23 ", "1, 23, 355, 23", "numeric"},
		{"", "", "empty"}, {" \n\t", "", "empty"},
		{"[]", "", "withheld"}, {"0, 1", "", "withheld"}, {"356", "", "withheld"},
		{"1234567890123456789", "", "withheld"}, {"00001", "", "withheld"},
		{"1.2", "", "withheld"}, {"127.0.0.1", "", "withheld"},
		{"-1 2", "", "withheld"}, {"1e2", "", "withheld"},
		{"<script>23</script>", "", "withheld"}, {"https://example.com 23 24", "", "withheld"},
		{"provider 23 24 25", "", "withheld"}, {"23\u200b24", "", "withheld"},
		{strings.Repeat("1 ", 2001), "", "withheld"}, {strings.Repeat(" ", 16001) + "1", "", "withheld"},
	} {
		answer, state := publicNumericAnswer(tc.input)
		require.Equal(t, tc.output, answer)
		require.Equal(t, tc.state, state)
	}
}

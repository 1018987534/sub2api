package intelligence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
	"github.com/stretchr/testify/require"
)

type replyScorer struct {
	got     []lmfpd.Output
	calls   int
	failure error
}

func (s *replyScorer) BuiltAt() string { return "fixture" }
func (s *replyScorer) Analyze(outputs []lmfpd.Output, strict bool) (*lmfpd.Analysis, error) {
	s.calls++
	s.got = outputs
	if !strict {
		return nil, errors.New("expected strict analysis")
	}
	if s.failure != nil {
		return nil, s.failure
	}
	a := &lmfpd.Analysis{Decision: "unscorable"}
	for i := range outputs {
		a.Diagnostics = append(a.Diagnostics, lmfpd.Diagnostic{Index: i, MinimumNumbers: 171})
	}
	return a, nil
}

func TestDubiasOnlyCompleteUnscorableRoundsDegrade(t *testing.T) {
	mixed := "  " + strings.Repeat("17, ", 18) + " abc\n"
	answers := []string{mixed, "letters", "中文和字母 Ω"}
	for _, tc := range []struct {
		name    string
		success int
		fail    error
		reason  string
	}{
		{"three completed replies", 3, nil, "unscorable_answers"},
		{"rejected first request", 0, &SampleError{Code: "http_error", HTTPStatus: 429}, "sample_failed"},
		{"oversize after short reply", 1, &SampleError{Code: "response_too_large"}, "sample_failed"},
		{"throttle after two replies", 2, &SampleError{Code: "http_error", HTTPStatus: 429}, "sample_failed"},
		{"timeout", 2, context.DeadlineExceeded, "sample_failed"},
		{"blank answer", 2, nil, "sample_failed"},
		{"scorer unavailable", 3, errors.New("private scoring failure"), "analysis_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := DefaultConfig(79)
			d := &replyScorer{}
			if tc.success == 3 {
				d.failure = tc.fail
			}
			calls := 0
			r := RunDubias(context.Background(), c, func(context.Context, Config, *Record) (string, error) {
				calls++
				if calls <= tc.success {
					return answers[calls-1], nil
				}
				if tc.fail == nil {
					return " \n\t", nil
				}
				return "private failed response", tc.fail
			}, func(context.Context) (DubiasScorer, error) { return d, nil })
			require.Equal(t, min(tc.success+1, 3), calls)
			require.Equal(t, min(tc.success, 1), d.calls)
			require.Len(t, d.got, tc.success)
			require.Equal(t, tc.reason, r.Fingerprint.Reason)
			require.NotContains(t, r.Answer, "private")
			r.Config = &c
			r.Fingerprint = nil // exercise the persisted representation, too
			detail := NewPublicRecordDetail(r)
			f := detail.Fingerprint
			require.Nil(t, f.Probability)
			require.Empty(t, f.Candidates)
			for i, output := range d.got {
				require.Equal(t, answers[i], output.Text)
				require.Equal(t, f.Samples[i].ExpectedCount, output.ExpectedCount)
				require.Empty(t, f.Samples[i].Answer)
				require.Equal(t, "withheld", f.Samples[i].AnswerState)
			}
			if tc.success > 0 && tc.reason != "analysis_failed" {
				require.Equal(t, 18, *f.Samples[0].ParsedNumbers)
				require.False(t, *f.Samples[0].Accepted)
			}
			if tc.success < 3 {
				failed := f.Samples[tc.success]
				require.Nil(t, failed.Accepted)
				require.Equal(t, "empty", failed.AnswerState)
				if tc.success == 1 {
					require.Contains(t, failed.Message, "大小限制")
				}
			}
			if tc.reason == "unscorable_answers" {
				require.Equal(t, "degraded", r.Status)
				require.Empty(t, r.Error)
				require.Equal(t, "error", detail.Status)
				require.True(t, detail.Unscorable)
				require.Contains(t, f.Message, "无法判定")
				require.NotContains(t, f.Message, "降智")
				require.NotContains(t, detail.Answer, "降智")
				require.NotContains(t, detail.Answer, "指纹不一致")
				require.Zero(t, *f.Samples[1].ParsedNumbers)
			} else {
				require.Equal(t, "error", r.Status)
				require.False(t, detail.Unscorable)
				require.Equal(t, tc.reason, r.Error)
				require.NotContains(t, f.Message, "降智")
			}
		})
	}
}

func TestDubiasLongAnswerIsCheckedInFullButNotStored(t *testing.T) {
	answer := strings.Repeat("X", maxStoredAnswerBytes) + " 19, 26, 42"
	d := &replyScorer{}
	c := DefaultConfig(1)
	r := RunDubias(context.Background(), c, func(context.Context, Config, *Record) (string, error) {
		return answer, nil
	}, func(context.Context) (DubiasScorer, error) { return d, nil })
	require.Equal(t, "degraded", r.Status)
	require.Len(t, d.got, 3)
	require.NotContains(t, r.Answer, "XXXXXX")
	r.Fingerprint = DecodeDubias(r.Answer)
	r.Config = &c
	for i, s := range NewPublicRecordDetail(r).Fingerprint.Samples {
		require.Equal(t, answer, d.got[i].Text)
		require.True(t, r.Fingerprint.Samples[i].AnswerOmitted)
		require.Empty(t, s.Answer)
		require.Equal(t, "withheld", s.AnswerState)
		require.Equal(t, 3, *s.ParsedNumbers)
	}
}

func TestDubiasCancelledRoundAnalyzesOnlyCompletedReplies(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := &replyScorer{}
	r := RunDubias(ctx, DefaultConfig(1), func(context.Context, Config, *Record) (string, error) {
		cancel()
		return "letters", nil
	}, func(context.Context) (DubiasScorer, error) { return d, nil })
	require.Equal(t, "cancelled_or_timeout", r.Error)
	require.Equal(t, "error", r.Status)
	require.Len(t, d.got, 1)
	require.Len(t, r.Fingerprint.Analysis.Diagnostics, 1)
}

func TestDubiasRealMixedAndUnscorableReplies(t *testing.T) {
	if os.Getenv("DUBIAS_CONFORMANCE") != "1" {
		t.Skip("opt-in real reference data check")
	}
	raw, err := os.ReadFile("testdata/dubias_conformance.json")
	require.NoError(t, err)
	var suite struct {
		Cases []struct {
			Name    string
			Outputs []lmfpd.Output
		}
	}
	require.NoError(t, json.Unmarshal(raw, &suite))
	d, err := LoadDubias(context.Background())
	require.NoError(t, err)
	for _, tc := range suite.Cases {
		if tc.Name == "not-model-sorted" {
			a, e := d.Analyze(tc.Outputs, true)
			require.NoError(t, e)
			status, reason := DubiasVerdict("gpt-6.3-astra", a)
			require.Equal(t, "degraded", status)
			require.Equal(t, "unscorable_sequence", reason)
			require.Nil(t, a.Probability)
		}
	}
	replies := suite.Cases[0].Outputs
	base, err := d.Analyze(replies, true)
	require.NoError(t, err)
	require.Equal(t, "scored", base.Decision)
	replies[0].Text = "说明 abc " + replies[0].Text + " uma"
	mixed, err := d.Analyze(replies, true)
	require.NoError(t, err)
	require.Equal(t, base.Probability, mixed.Probability)
	require.Equal(t, base.Prediction, mixed.Prediction)
	require.Equal(t, 3, mixed.UsedOutputs)
	// The minimum is per question, not a fixed 172 for every round.
	numbers := lmfpd.ParseNumbers(replies[2].Text)
	require.GreaterOrEqual(t, len(numbers), 172)
	for _, n := range []int{44, 171, 172} {
		trial := append([]lmfpd.Output(nil), replies...)
		trial[2] = lmfpd.Output{ExpectedCount: 312, Text: fmt.Sprint(numbers[:n])}
		a, err := d.Analyze(trial, true)
		require.NoError(t, err)
		require.Equal(t, 172, a.Diagnostics[2].MinimumNumbers)
		require.Equal(t, n >= 172, a.Diagnostics[2].Accepted)
		if n < 172 {
			status, reason := DubiasVerdict("gpt-6.3-astra", a)
			require.Equal(t, "degraded", status)
			require.Equal(t, "unscorable_answers", reason)
			require.Nil(t, a.Probability)
		} else {
			require.Equal(t, 3, a.UsedOutputs)
		}
	}
	for _, answer := range []string{"letters", strings.Repeat("12, ", 18) + "uma"} {
		replies[0] = lmfpd.Output{Text: answer, ExpectedCount: 310}
		a, e := d.Analyze(replies, true)
		require.NoError(t, e)
		require.Equal(t, 171, a.Diagnostics[0].MinimumNumbers)
		require.Equal(t, 2, a.UsedOutputs)
		require.Equal(t, "unscorable", a.Decision)
		status, reason := DubiasVerdict("gpt-6.3-astra", a)
		require.Equal(t, "degraded", status)
		require.Equal(t, "unscorable_answers", reason)
		require.Nil(t, a.Probability)
	}
}

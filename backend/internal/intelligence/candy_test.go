package intelligence

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
)

func TestCandySingleQuestionExactAnswerAndProtocols(t *testing.T) {
	for _, protocol := range []string{"responses", "chat_completions", "messages"} {
		for _, answer := range []string{"21", " ２１\n", "29", "15", "121", "不是21，而是29", "**21**", "21颗", "手感"} {
			t.Run(protocol+answer, func(t *testing.T) {
				c := DefaultConfig(5)
				c.Detector = DetectorCandy
				c.Protocol = protocol
				n := 0
				r := RunSelectedDetection(context.Background(), c, func(_ context.Context, actual Config, sample *Record) (string, error) {
					n++
					require.Equal(t, c.Model, actual.Model)
					require.Equal(t, c.ReasoningEffort, actual.ReasoningEffort)
					require.Equal(t, CandyPrompt+candyInstruction, actual.Prompt)
					require.NotContains(t, actual.Prompt, "21")
					_, body, err := ProbeRequest(actual)
					require.NoError(t, err)
					require.Contains(t, string(body), "model")
					sample.AccountID = 9
					sample.RequestID = "client:one"
					return answer, nil
				}, func(context.Context) (DubiasScorer, error) {
					t.Fatal("candy must not load fingerprint reference")
					return nil, nil
				}, nil)
				require.Equal(t, 1, n)
				require.Nil(t, r.Fingerprint)
				require.NotNil(t, r.Candy)
				require.Equal(t, int64(9), r.AccountID)
				expected := "degraded"
				if answer == "21" || answer == " ２１\n" {
					expected = "normal"
				}
				require.Equal(t, expected, r.Status)
				require.Equal(t, answer, DecodeCandy(r.Answer).Answer)
				if expected == "normal" {
					r.Config = &c
					require.Equal(t, "21", NewPublicRecordDetail(r).Candy.Answer)
				}
			})
		}
	}
}

func TestCandyFailureDiagnosticsAndPublicPrivacy(t *testing.T) {
	c := DefaultConfig(5)
	c.Detector = DetectorCandy
	for _, failure := range []error{&SampleError{Code: "fixed_account_admission_rejected"}, &SampleError{Code: "network_error"}, context.Canceled, context.DeadlineExceeded, errors.New("secret-provider.example")} {
		r := RunSelectedDetection(context.Background(), c, func(_ context.Context, _ Config, s *Record) (string, error) {
			s.AccountID = 4
			s.RequestID = "private-id"
			return "", failure
		}, nil, nil)
		require.Equal(t, "error", r.Status)
		require.NotContains(t, r.Answer, "secret-provider")
		r.Config = &c
		d := NewPublicRecordDetail(r)
		require.True(t, d.Unscorable)
		require.NotNil(t, d.Candy)
		require.Equal(t, "error", d.Status)
	}
	for _, answer := range []string{"21", "29", "https://private.example sk-secret"} {
		r := RunSelectedDetection(context.Background(), c, func(_ context.Context, _ Config, s *Record) (string, error) { s.AccountID = 4; return answer, nil }, nil, &DubiasSelection{Source: "traffic", Reason: "popular"})
		r.Config = &c
		d := NewPublicRecordDetail(r)
		raw, err := json.Marshal(d)
		require.NoError(t, err)
		for _, secret := range []string{"private.example", "sk-secret", "account_id", "selection", "prompt", "request_id"} {
			require.NotContains(t, string(raw), secret)
		}
		if strings.Contains(answer, "https") {
			require.Empty(t, d.Candy.Answer)
		} else {
			require.Equal(t, answer, d.Candy.Answer)
		}
	}
}

func TestDetectorModeKeepsCommonConfig(t *testing.T) {
	original := DefaultConfig(5)
	original.APIKeyID = 12
	original.Model = "gpt-6.1-sol"
	original.TimeoutSeconds = 123
	original.IntervalMinutes = 7
	for _, d := range []string{DetectorCandy, DetectorDubias} {
		c := (DetectorMode{Detector: d, Version: 5}).Apply(original)
		require.Equal(t, original.APIKeyID, c.APIKeyID)
		require.Equal(t, original.Model, c.Model)
		require.Equal(t, 123, c.TimeoutSeconds)
		require.Equal(t, 7, c.IntervalMinutes)
		require.Equal(t, 5, c.DetectorVersion)
		require.Equal(t, d, c.Detector)
		require.NoError(t, c.Validate())
	}
	require.False(t, ValidDetector("invalid"))
}

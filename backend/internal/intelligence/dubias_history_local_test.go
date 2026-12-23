package intelligence

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
	"github.com/stretchr/testify/require"
)

type savedAuditScorer struct{ analysis *lmfpd.Analysis }

func (s savedAuditScorer) BuiltAt() string { return "saved-audit" }
func (s savedAuditScorer) Analyze([]lmfpd.Output, bool) (*lmfpd.Analysis, error) {
	return s.analysis, nil
}

func TestDubiasSavedAuditReplay(t *testing.T) {
	path := os.Getenv("DUBIAS_AUDIT_PATH")
	if path == "" {
		t.Skip("requires local sanitized audit evidence")
	}
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var evidence struct {
		Records []struct {
			Model, Status, Reason string
			Analysis              *lmfpd.Analysis
			Samples               []struct {
				AccountID int64 `json:"account_id"`
			}
		}
	}
	require.NoError(t, json.Unmarshal(raw, &evidence))
	before, after := map[string]int{}, map[string]int{}
	aliasMatches, unscorable, unchanged, failedCalls := 0, 0, 0, 0
	for _, saved := range evidence.Records {
		c := DefaultConfig(1)
		c.Model = saved.Model
		calls := 0
		r := RunDubias(context.Background(), c, func(_ context.Context, actual Config, sample *Record) (string, error) {
			require.Equal(t, saved.Model, actual.Model)
			calls++
			if calls <= len(saved.Samples) {
				sample.AccountID = saved.Samples[calls-1].AccountID
			}
			if saved.Reason == "sample_failed" && calls == len(saved.Samples) {
				return "", errors.New("fixture failure")
			}
			return "fixture", nil
		}, func(context.Context) (DubiasScorer, error) { return savedAuditScorer{saved.Analysis}, nil })
		before[saved.Status]++
		after[r.Status]++
		if saved.Reason == "model_not_in_reference" && saved.Model == "gpt-6.1-sol" {
			require.Equal(t, "normal", r.Status)
			require.Equal(t, "fingerprint_match", r.Fingerprint.Reason)
			aliasMatches++
		} else if saved.Reason == "insufficient_evidence" && saved.Analysis != nil && saved.Analysis.Decision == "unscorable" && len(saved.Samples) == 3 {
			require.Equal(t, "degraded", r.Status)
			require.Equal(t, "unscorable_answers", r.Fingerprint.Reason)
			unscorable++
		} else {
			require.Equal(t, saved.Status, r.Status)
			require.Equal(t, saved.Reason, r.Fingerprint.Reason)
			unchanged++
		}
		if saved.Reason == "sample_failed" {
			require.Equal(t, len(saved.Samples), calls)
			failedCalls++
		} else {
			require.Equal(t, 3, calls)
		}
	}
	require.Equal(t, 382, len(evidence.Records))
	require.Equal(t, 59, aliasMatches)
	require.Equal(t, 7, unscorable)
	require.Equal(t, 316, unchanged)
	require.Equal(t, 5, failedCalls)
	require.Equal(t, map[string]int{"normal": 358, "degraded": 7, "error": 17}, after)
	t.Logf("saved_records=%d alias_matches=%d unscorable=%d unchanged=%d failed_rounds_still_stop=%d before=%v after=%v", len(evidence.Records), aliasMatches, unscorable, unchanged, failedCalls, before, after)
}

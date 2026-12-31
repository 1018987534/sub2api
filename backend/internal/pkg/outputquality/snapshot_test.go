package outputquality

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadSnapshotValidationAndStale(t *testing.T) {
	now := time.Now()
	old := now.Add(-10 * time.Minute)
	for _, kind := range []string{"valid", "extended", "stale", "bad_scope", "bad_counts", "bad_date", "bad_gaps", "bad_nontext", "bad_text_gap", "negative_text_gap", "bad_recent", "absent"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			s := unavailable(now)
			s.Status = "ready"
			s.UpdatedAt = &now
			s.Counts = Counts{TotalCalls: 10, ObservedCalls: 8, BlankCalls: 2, BlankMessages: 3}
			switch kind {
			case "extended":
				s.TextGapCalls = 2
				s.NonTextCalls = 3
				s.TelemetryCalls = 9
				s.CoverageGaps = map[string]int64{"legacy_partial": 1, "no_telemetry": 1}
				s.CurrentDetector = &DetectorCoverage{Since: old.Format(time.RFC3339Nano), TotalCalls: 4, ObservedCalls: 4}
			case "bad_gaps":
				s.CoverageGaps = map[string]int64{"no_telemetry": 3}
			case "bad_nontext":
				s.NonTextCalls = 9
			case "bad_text_gap":
				s.TextGapCalls = 11
			case "negative_text_gap":
				s.TextGapCalls = -1
			case "bad_recent":
				s.CurrentDetector = &DetectorCoverage{Since: now.Format(time.RFC3339Nano), TotalCalls: 1, ObservedCalls: 2}
			case "stale":
				s.UpdatedAt = &old
			case "bad_scope":
				s.Scope = "all_groups"
			case "bad_counts":
				s.BlankCalls = 9
			case "bad_date":
				s.Date = "1999-01-01"
			}
			if kind != "absent" {
				b, _ := json.Marshal(s)
				os.WriteFile(filepath.Join(root, "snapshot.json"), b, 0600)
			}
			got := ReadSnapshot(root, now)
			switch kind {
			case "valid", "extended":
				if got.Status != "ready" || got.BlankCalls != 2 {
					t.Fatalf("%+v", got)
				}
				if kind == "extended" && (got.TextGapCalls != 2 || got.NonTextCalls != 3 || got.CurrentDetector == nil || got.CoverageGaps["no_telemetry"] != 1) {
					t.Fatalf("extension lost: %+v", got)
				}
			case "stale":
				if got.Status != "stale" || got.BlankCalls != 2 {
					t.Fatal("stale data was reset")
				}
			default:
				if got.Status != "unavailable" {
					t.Fatal("invalid snapshot accepted")
				}
			}
		})
	}
}
func TestSnapshotRejectsSymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "outside")
	os.WriteFile(target, []byte("{}"), 0600)
	os.Symlink(target, filepath.Join(root, "snapshot.json"))
	if ReadSnapshot(root, time.Now()).Status != "unavailable" {
		t.Fatal("followed symlink")
	}
}

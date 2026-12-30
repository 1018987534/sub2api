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
	for _, kind := range []string{"valid", "stale", "bad_scope", "bad_counts", "bad_date", "absent"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			s := unavailable(now)
			s.Status = "ready"
			s.UpdatedAt = &now
			s.Counts = Counts{TotalCalls: 10, ObservedCalls: 8, BlankCalls: 2, BlankMessages: 3}
			switch kind {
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
			case "valid":
				if got.Status != "ready" || got.BlankCalls != 2 {
					t.Fatalf("%+v", got)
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

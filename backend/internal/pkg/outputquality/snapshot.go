package outputquality

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Counts struct {
	TextGapCalls   int64 `json:"text_gap_calls"`
	NonTextCalls   int64 `json:"non_text_calls"`
	TelemetryCalls int64 `json:"telemetry_calls"`
	TotalCalls     int64 `json:"total_calls"`
	BlankCalls     int64 `json:"blank_calls"`
	ObservedCalls  int64 `json:"observed_calls"`
	BlankMessages  int64 `json:"blank_messages"`
}
type AccountStats struct {
	AccountID int64  `json:"account_id"`
	Account   string `json:"account"`
	Counts
	LastBlankAt         *time.Time `json:"last_blank_at"`
	UnmatchedBlankCalls int64      `json:"unmatched_blank_calls"`
}
type DetectorCoverage struct {
	Since         string `json:"since"`
	TotalCalls    int64  `json:"total_calls"`
	ObservedCalls int64  `json:"observed_calls"`
}
type Snapshot struct {
	CoverageGaps    map[string]int64  `json:"coverage_gaps,omitempty"`
	CurrentDetector *DetectorCoverage `json:"current_detector,omitempty"`
	TotalsAvailable bool              `json:"totals_available"`
	Version         int               `json:"version"`
	Scope           string            `json:"scope"`
	GroupPlatform   string            `json:"group_platform"`
	Status          string            `json:"status"`
	Date            string            `json:"date"`
	Timezone        string            `json:"timezone"`
	UpdatedAt       *time.Time        `json:"updated_at"`
	WindowStart     *time.Time        `json:"window_start"`
	WindowEnd       *time.Time        `json:"window_end"`
	EnabledSince    string            `json:"enabled_since"`
	Counts
	UnmatchedBlankCalls  int64          `json:"unmatched_blank_calls"`
	TelemetryDropped     uint64         `json:"telemetry_dropped"`
	TelemetryWriteErrors uint64         `json:"telemetry_write_errors"`
	Accounts             []AccountStats `json:"accounts"`
}

var snapshotCache struct {
	sync.Mutex
	root  string
	until time.Time
	value Snapshot
}

func unavailable(now time.Time) Snapshot {
	return Snapshot{Version: 1, Scope: "gpt_groups", GroupPlatform: "openai", Status: "unavailable", Date: now.Format("2006-01-02"), Timezone: now.Location().String(), Accounts: []AccountStats{}}
}
func validCounts(c Counts) bool {
	return c.TextGapCalls >= 0 && c.TextGapCalls <= c.TotalCalls && c.NonTextCalls >= 0 && c.NonTextCalls <= c.ObservedCalls && c.TelemetryCalls >= 0 && c.TelemetryCalls <= c.TotalCalls && c.TotalCalls >= 0 && c.BlankCalls >= 0 && c.BlankCalls <= c.ObservedCalls && c.ObservedCalls <= c.TotalCalls && c.BlankMessages >= c.BlankCalls
}

// ReadSnapshot never touches the database and caps private file reads at 1 MiB.
// The lock is local to administrator statistics, never shared with scheduling.
func ReadSnapshot(root string, now time.Time) Snapshot {
	snapshotCache.Lock()
	defer snapshotCache.Unlock()
	if snapshotCache.root == root && now.Before(snapshotCache.until) && snapshotCache.value.Date == now.Format("2006-01-02") {
		return snapshotCache.value
	}
	s := unavailable(now)
	p := filepath.Join(root, "snapshot.json")
	st, err := os.Lstat(p)
	if err == nil && st.Mode().IsRegular() && st.Size() <= 1<<20 {
		if b, e := os.ReadFile(p); e == nil {
			var candidate Snapshot
			if json.Unmarshal(b, &candidate) == nil && candidate.Version == 1 && candidate.Scope == "gpt_groups" && candidate.GroupPlatform == "openai" && candidate.Date == s.Date && candidate.UpdatedAt != nil && validCounts(candidate.Counts) && len(candidate.Accounts) <= 2000 {
				valid := candidate.Status == "ready" || candidate.Status == "partial" || candidate.Status == "catching_up" || candidate.Status == "unavailable"
				for _, a := range candidate.Accounts {
					if !validCounts(a.Counts) || a.AccountID <= 0 || a.UnmatchedBlankCalls < 0 {
						valid = false
						break
					}
				}
				if len(candidate.CoverageGaps) > 0 {
					var missing int64
					for reason, n := range candidate.CoverageGaps {
						if len(reason) > 64 || n < 0 {
							valid = false
						}
						missing += n
					}
					if missing != candidate.TotalCalls-candidate.ObservedCalls {
						valid = false
					}
				}
				if recent := candidate.CurrentDetector; recent != nil {
					since, err := time.Parse(time.RFC3339Nano, recent.Since)
					if err != nil || recent.TotalCalls < 0 || recent.ObservedCalls < 0 || recent.ObservedCalls > recent.TotalCalls || since.After(*candidate.UpdatedAt) {
						valid = false
					}
				}
				if valid {
					s = candidate
					if now.Sub(*s.UpdatedAt) > 3*time.Minute || s.UpdatedAt.After(now.Add(time.Minute)) {
						s.Status = "stale"
					}
				}
			}
		}
	}
	if s.Accounts == nil {
		s.Accounts = []AccountStats{}
	}
	snapshotCache.root = root
	snapshotCache.until = now.Add(15 * time.Second)
	snapshotCache.value = s
	return s
}

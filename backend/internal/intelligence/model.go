// Package intelligence owns the optional V2 probe. It does not import official
// monitor implementations, and stores no credentials.
package intelligence

import (
	"errors"
	"strings"
	"time"
)

var ErrConflict = errors.New("configuration changed or probe already running")
var ErrInvalid = errors.New("invalid intelligence check configuration")
var ErrDuplicateModel = errors.New("同一分组不能重复配置相同模型")
var ErrModelLimit = errors.New("分组检测模型数量已达上限")
var ErrInvalidPauseThreshold = errors.New("暂停门槛必须是 1 到 100 之间的整数")

const (
	MaxGroupModels        = 8
	DefaultPauseThreshold = 1
	MaxPauseThreshold     = 100
)

func ValidPauseThreshold(count int) bool {
	return count >= DefaultPauseThreshold && count <= MaxPauseThreshold
}

// GroupEligible is the shared scope for group probes; account recovery has its
// own queue and does not depend on this group configuration.
func GroupEligible(name, status string) bool {
	return status == "active" && strings.Contains(name, "不降智")
}

const DetectorDubias = "dubias-v1"
const DetectorCandy = "candy-v1"

type Config struct {
	Detector        string   `json:"detector,omitempty"`
	DetectorVersion int      `json:"detector_version,omitempty"`
	GroupID         int64    `json:"group_id"`
	ProbeID         int64    `json:"probe_id,omitempty"` // 0 identifies a legacy stored configuration.
	Version         int      `json:"version"`
	Enabled         bool     `json:"enabled"`
	IntervalMinutes int      `json:"interval_minutes"`
	Model           string   `json:"model"`
	ReasoningEffort string   `json:"reasoning_effort"`
	Protocol        string   `json:"protocol"`
	Prompt          string   `json:"prompt"`
	TimeoutSeconds  int      `json:"timeout_seconds"`
	APIKeyID        int64    `json:"api_key_id"`
	MatchMode       string   `json:"match_mode"`
	Expected        []string `json:"expected"`
	UpdatedBy       int64    `json:"updated_by"`
}

type ProbeKey struct{ GroupID, ProbeID int64 }

func (c Config) Key() ProbeKey { return ProbeKey{c.GroupID, c.ProbeID} }

type Record struct {
	EnteredAt         *time.Time    `json:"entered_at,omitempty"` // Admin-only transition evidence.
	Backfilled        bool          `json:"backfilled,omitempty"`
	SampleStopReason  string        `json:"-"`
	SampleLimitReason string        `json:"-"`
	SampleRetries     []DubiasRetry `json:"-"` // Transient, copied into the current sample only.
	Fingerprint       *DubiasResult `json:"fingerprint,omitempty"`
	Candy             *CandyResult  `json:"candy,omitempty"`
	AccountID         int64         `json:"account_id,omitempty"`
	AccountName       string        `json:"account_name,omitempty"` // Populated only for administrator history.
	GroupName         string        `json:"group_name,omitempty"`   // Populated only for administrator history.
	RequestID         string        `json:"-"`
	Paused            bool          `json:"paused,omitempty"`
	ID                int64         `json:"id"`
	GroupID           int64         `json:"group_id"`
	CheckedAt         time.Time     `json:"checked_at"`
	DurationMS        int64         `json:"duration_ms"`
	Status            string        `json:"status"`
	Answer            string        `json:"answer,omitempty"`
	Error             string        `json:"error,omitempty"`
	Config            *Config       `json:"config,omitempty"`
}

// TimelineRecord contains only the fields that the public chart needs.
type TimelineRecord struct {
	ID         int64     `json:"id"`
	GroupID    int64     `json:"group_id"`
	CheckedAt  time.Time `json:"checked_at"`
	DurationMS int64     `json:"duration_ms"`
	Status     string    `json:"status"`
	Unscorable bool      `json:"unscorable,omitempty"`
}

type Claim struct {
	Config Config
	Token  string
}

func DefaultConfig(groupID int64) Config {
	return Config{Detector: DetectorDubias, GroupID: groupID, IntervalMinutes: 10, Model: "gpt-6.3-astra", ReasoningEffort: "high", Protocol: "responses", TimeoutSeconds: 900, Expected: []string{}}
}

func (c Config) Validate() error {
	if c.GroupID <= 0 || c.ProbeID < 0 || c.Version < 0 || c.IntervalMinutes < 1 || c.IntervalMinutes > 1440 || c.TimeoutSeconds < 5 || c.TimeoutSeconds > 900 || len(c.Model) > 128 || strings.TrimSpace(c.Model) == "" || c.APIKeyID < 0 || (c.Enabled && c.APIKeyID == 0) {
		return ErrInvalid
	}
	if c.Protocol != "responses" && c.Protocol != "chat_completions" && c.Protocol != "messages" {
		return ErrInvalid
	}
	if c.ReasoningEffort != "low" && c.ReasoningEffort != "medium" && c.ReasoningEffort != "high" && c.ReasoningEffort != "xhigh" && c.ReasoningEffort != "none" {
		return ErrInvalid
	}
	if c.DetectorVersion < 0 || (c.Detector != "" && !ValidDetector(c.Detector)) {
		return ErrInvalid
	}
	return nil
}

// ForExecution upgrades live settings, never immutable historical snapshots.
func (c Config) ForExecution() Config {
	if c.Detector == DetectorCandy {
		c.Prompt, c.MatchMode, c.Expected = CandyPrompt, "exact", []string{"21"}
		return c
	}
	c.Detector = DetectorDubias
	c.Prompt, c.MatchMode = "", ""
	c.Expected = []string{}
	return c
}

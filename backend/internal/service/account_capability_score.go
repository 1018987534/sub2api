package service

// T3 conversation scores describe observed task performance, not measured IQ.
// They are administrator-only observations and are never scheduling inputs.
import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const CapabilityScoreRubric = "t3-task-performance-v1"
const CapabilityScoreSettingPrefix = "admin_t3_capability_day_v1:"

var capabilityScoreWeights = map[string]float64{
	"understanding": 10, "constraints": 15, "reasoning": 15, "tools": 15,
	"verification": 15, "correction": 10, "continuity": 10, "truthfulness": 10,
}

type CapabilityScoreRepository interface {
	GetValuesByPrefixes(context.Context, ...string) (map[string]string, error)
	CompareAndSetValue(context.Context, string, *string, *string) (bool, error)
}

type CapabilityScoreUsageReader interface {
	GetCapabilityScoreUsage(context.Context, int64) (*UsageLog, error)
}

type CapabilityScoreSample struct {
	UsageID     int64               `json:"usage_id"`
	ThreadID    string              `json:"thread_id"`
	MessageID   string              `json:"message_id"`
	ActualModel string              `json:"actual_model"`
	TaskType    string              `json:"task_type"`
	Dimensions  map[string]*float64 `json:"dimensions"`
	Rationale   string              `json:"rationale"`
}

type CapabilityScoreAccount struct {
	AccountID        int64                   `json:"account_id"`
	ScheduledCalls   int                     `json:"scheduled_calls"`
	ScheduledUsageID int64                   `json:"scheduled_usage_id"`
	Assessment       string                  `json:"assessment"`
	Samples          []CapabilityScoreSample `json:"samples"`
}

type CapabilityScoreCoverage struct {
	CandidateTasks    int  `json:"candidate_tasks"`
	ReviewedTasks     int  `json:"reviewed_tasks"`
	AssociatedCalls   int  `json:"associated_calls"`
	UnassociatedCalls int  `json:"unassociated_calls"`
	TotalReplies      int  `json:"total_replies"`
	ReviewedReplies   int  `json:"reviewed_replies"`
	Complete          bool `json:"complete"`
}

type CapabilityScoreDay struct {
	Rubric      string                   `json:"rubric"`
	Date        string                   `json:"date"`
	WindowStart time.Time                `json:"window_start"`
	WindowEnd   time.Time                `json:"window_end"`
	Coverage    CapabilityScoreCoverage  `json:"coverage"`
	Accounts    []CapabilityScoreAccount `json:"accounts"`
}

type CapabilityScoreDayRecord struct {
	Day       *CapabilityScoreDay `json:"day"`
	UpdatedAt time.Time           `json:"updated_at"`
	Revision  string              `json:"revision"`
}

type AccountCapabilityScoreSummary struct {
	AccountID        int64     `json:"account_id"`
	AverageScore     *float64  `json:"average_score"`
	DailyScore       *float64  `json:"daily_score"`
	ScoredDays       int       `json:"scored_days"`
	ReviewedSamples  int       `json:"reviewed_samples"`
	LatestSamples    int       `json:"latest_samples"`
	LatestDate       string    `json:"latest_date"`
	WindowEnd        time.Time `json:"window_end"`
	CoverageComplete bool      `json:"coverage_complete"`
	Assessment       string    `json:"assessment"`
}

func capabilityBad(message string) error {
	return infraerrors.BadRequest("CAPABILITY_SCORE_INVALID", message)
}

func capabilityDate(value string) (time.Time, error) {
	day, err := time.ParseInLocation(time.DateOnly, value, time.FixedZone("Asia/Shanghai", 8*3600))
	if err != nil || day.Format(time.DateOnly) != value {
		return time.Time{}, capabilityBad("date must be a Beijing YYYY-MM-DD")
	}
	return day, nil
}

// A null dimension means not applicable, never a zero score or an assumed pass.
func CapabilitySampleScore(sample CapabilityScoreSample) (float64, error) {
	if len(sample.Dimensions) != len(capabilityScoreWeights) {
		return 0, capabilityBad("all eight dimensions must be explicit, using null when not applicable")
	}
	var earned, maximum float64
	for name, weight := range capabilityScoreWeights {
		value, exists := sample.Dimensions[name]
		if !exists {
			return 0, capabilityBad("unknown or missing score dimension")
		}
		if value == nil {
			continue
		}
		if math.IsNaN(*value) || math.IsInf(*value, 0) || *value < 0 || *value > weight {
			return 0, capabilityBad("dimension score is out of range")
		}
		earned += *value
		maximum += weight
	}
	if maximum == 0 {
		return 0, capabilityBad("a score requires applicable evidence")
	}
	return earned * 100 / maximum, nil
}

func validateCapabilityDay(day *CapabilityScoreDay) error {
	start, err := capabilityDate(day.Date)
	if err != nil {
		return err
	}
	hours := day.WindowEnd.Sub(start)
	if day.Rubric != CapabilityScoreRubric || !day.WindowStart.Equal(start) || (hours != 20*time.Hour && hours != 24*time.Hour) || day.WindowEnd.After(time.Now()) {
		return capabilityBad("use the supported rubric and an elapsed Beijing [00:00,20:00) or [00:00,24:00) window")
	}
	c := day.Coverage
	if c.CandidateTasks < 0 || c.ReviewedTasks < 0 || c.ReviewedTasks > c.CandidateTasks || c.AssociatedCalls < 0 || c.UnassociatedCalls < 0 || c.TotalReplies < 0 || c.ReviewedReplies < 0 || c.ReviewedReplies > c.TotalReplies {
		return capabilityBad("invalid coverage counts")
	}
	if c.Complete && (c.ReviewedTasks != c.CandidateTasks || c.UnassociatedCalls != 0 || c.ReviewedReplies != c.TotalReplies) {
		return capabilityBad("incomplete evidence cannot be marked complete")
	}
	if len(day.Accounts) > 500 {
		return capabilityBad("too many accounts")
	}
	accounts, usages, messages := map[int64]bool{}, map[int64]bool{}, map[string]bool{}
	total, samples := 0, 0
	for i := range day.Accounts {
		a := &day.Accounts[i]
		if a.AccountID <= 0 || accounts[a.AccountID] || a.ScheduledCalls <= 0 || a.ScheduledUsageID <= 0 || len(a.Samples) > a.ScheduledCalls || len(a.Assessment) > 1200 {
			return capabilityBad("only unique actually scheduled accounts with usage evidence may be submitted")
		}
		accounts[a.AccountID] = true
		total += a.ScheduledCalls
		for _, sample := range a.Samples {
			key := sample.ThreadID + "\x00" + sample.MessageID
			if sample.UsageID <= 0 || usages[sample.UsageID] || messages[key] || sample.ThreadID == "" || len(sample.ThreadID) > 300 || sample.MessageID == "" || len(sample.MessageID) > 400 || sample.ActualModel == "" || len(sample.ActualModel) > 200 || strings.TrimSpace(sample.Rationale) == "" || len(sample.Rationale) > 1200 {
				return capabilityBad("each scored episode needs unique usage/message identity and a short evidence assessment")
			}
			switch sample.TaskType {
			case "question", "coding", "long_context_tools", "operations", "analysis", "other":
			default:
				return capabilityBad("auxiliary or synthetic requests cannot be scored as business work")
			}
			if _, err := CapabilitySampleScore(sample); err != nil {
				return err
			}
			usages[sample.UsageID], messages[key] = true, true
			samples++
		}
		sort.Slice(a.Samples, func(i, j int) bool { return a.Samples[i].UsageID < a.Samples[j].UsageID })
	}
	if total != c.AssociatedCalls || samples > c.ReviewedReplies || samples > 2000 {
		return capabilityBad("score evidence and inventory counts disagree")
	}
	sort.Slice(day.Accounts, func(i, j int) bool { return day.Accounts[i].AccountID < day.Accounts[j].AccountID })
	return nil
}

func capabilityRevision(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func capabilityOwnerPrefix(owner int64) string {
	return CapabilityScoreSettingPrefix + strconv.FormatInt(owner, 10) + ":"
}

func (s *SettingService) capabilityRepository() (CapabilityScoreRepository, error) {
	if s == nil {
		return nil, fmt.Errorf("capability score storage is unavailable")
	}
	repo, ok := s.settingRepo.(CapabilityScoreRepository)
	if !ok {
		return nil, fmt.Errorf("capability score storage does not support atomic updates")
	}
	return repo, nil
}

func (s *SettingService) GetCapabilityScoreDay(ctx context.Context, owner int64, date string) (*CapabilityScoreDayRecord, error) {
	if owner <= 0 {
		return nil, capabilityBad("an authenticated owner is required")
	}
	if _, err := capabilityDate(date); err != nil {
		return nil, err
	}
	if _, err := s.capabilityRepository(); err != nil {
		return nil, err
	}
	raw, err := s.settingRepo.GetValue(ctx, capabilityOwnerPrefix(owner)+date)
	if errors.Is(err, ErrSettingNotFound) {
		return &CapabilityScoreDayRecord{Revision: "absent"}, nil
	}
	if err != nil {
		return nil, err
	}
	var result CapabilityScoreDayRecord
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		return nil, fmt.Errorf("invalid stored capability score: %w", err)
	}
	if result.Day == nil || result.Day.Date != date || result.Day.Rubric != CapabilityScoreRubric {
		return nil, fmt.Errorf("invalid stored capability score identity")
	}
	result.Revision = capabilityRevision(raw)
	return &result, nil
}

// Save is a single settings-row CAS: a replay replaces a date, never adds a day.
// Evidence is independently read from production usage, not trusted counters.
func (s *SettingService) SaveCapabilityScoreDay(ctx context.Context, owner int64, day CapabilityScoreDay, expected string, usage CapabilityScoreUsageReader) (*CapabilityScoreDayRecord, error) {
	if err := validateCapabilityDay(&day); err != nil {
		return nil, err
	}
	repo, err := s.capabilityRepository()
	if err != nil {
		return nil, err
	}
	current, err := s.GetCapabilityScoreDay(ctx, owner, day.Date)
	if err != nil {
		return nil, err
	}
	canonical, _ := json.Marshal(day)
	if current.Day != nil {
		before, _ := json.Marshal(current.Day)
		if string(before) == string(canonical) {
			return current, nil
		}
	}
	if expected != current.Revision {
		return nil, infraerrors.Conflict("CAPABILITY_SCORE_CONFLICT", "the day changed; read it again before writing")
	}
	if current.Day != nil && day.WindowEnd.Before(current.Day.WindowEnd) {
		return nil, capabilityBad("a completed window cannot be replaced with a shorter one")
	}
	if usage == nil {
		return nil, fmt.Errorf("usage evidence reader is unavailable")
	}
	cache := map[int64]*UsageLog{}
	check := func(id, account int64, model string) error {
		row, ok := cache[id]
		if !ok {
			var err error
			row, err = usage.GetCapabilityScoreUsage(ctx, id)
			if err != nil {
				return fmt.Errorf("read capability usage evidence: %w", err)
			}
			cache[id] = row
		}
		if row == nil || row.AccountID != account || row.UserID != owner || row.CreatedAt.Before(day.WindowStart) || !row.CreatedAt.Before(day.WindowEnd) {
			return capabilityBad("usage evidence does not belong to this owner, account and window")
		}
		if model != "" {
			actual := ""
			if row.UpstreamResponseModel != nil {
				actual = strings.TrimSpace(*row.UpstreamResponseModel)
			}
			if actual == "" && row.UpstreamModel != nil {
				actual = strings.TrimSpace(*row.UpstreamModel)
			}
			// UsageLog documents nil upstream_model as no mapping, not a
			// license to replace the observed model with an account name.
			if actual == "" && row.UpstreamModel == nil {
				actual = row.RequestedModel
				if actual == "" {
					actual = row.Model
				}
			}
			if actual == "" || actual != model {
				return capabilityBad("actual model must match observed outbound/response usage evidence")
			}
		}
		return nil
	}
	for _, account := range day.Accounts {
		if err := check(account.ScheduledUsageID, account.AccountID, ""); err != nil {
			return nil, err
		}
		for _, sample := range account.Samples {
			if err := check(sample.UsageID, account.AccountID, sample.ActualModel); err != nil {
				return nil, err
			}
		}
	}
	result := &CapabilityScoreDayRecord{Day: &day, UpdatedAt: time.Now().UTC()}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	var before *string
	if current.Day != nil {
		value, err := s.settingRepo.GetValue(ctx, capabilityOwnerPrefix(owner)+day.Date)
		if err != nil {
			return nil, err
		}
		if capabilityRevision(value) != expected {
			return nil, infraerrors.Conflict("CAPABILITY_SCORE_CONFLICT", "the day changed while checking evidence")
		}
		before = &value
	}
	after := string(raw)
	ok, err := repo.CompareAndSetValue(ctx, capabilityOwnerPrefix(owner)+day.Date, before, &after)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, infraerrors.Conflict("CAPABILITY_SCORE_CONFLICT", "concurrent score update was not overwritten")
	}
	result.Revision = capabilityRevision(after)
	return result, nil
}

func (s *SettingService) AccountCapabilityScoreSummaries(ctx context.Context, owner int64) ([]AccountCapabilityScoreSummary, error) {
	if owner <= 0 {
		return nil, capabilityBad("an authenticated owner is required")
	}
	repo, err := s.capabilityRepository()
	if err != nil {
		return nil, err
	}
	values, err := repo.GetValuesByPrefixes(ctx, capabilityOwnerPrefix(owner))
	if err != nil {
		return nil, err
	}
	rows := map[int64]*AccountCapabilityScoreSummary{}
	sums := map[int64]float64{}
	for key, raw := range values {
		var record CapabilityScoreDayRecord
		if err := json.Unmarshal([]byte(raw), &record); err != nil {
			return nil, fmt.Errorf("invalid capability score history: %w", err)
		}
		if record.Day == nil || key != capabilityOwnerPrefix(owner)+record.Day.Date {
			return nil, fmt.Errorf("invalid capability score history identity")
		}
		if err := validateCapabilityDay(record.Day); err != nil {
			return nil, fmt.Errorf("invalid capability score history: %w", err)
		}
		for _, account := range record.Day.Accounts {
			row := rows[account.AccountID]
			if row == nil {
				row = &AccountCapabilityScoreSummary{AccountID: account.AccountID}
				rows[account.AccountID] = row
			}
			var daily *float64
			if len(account.Samples) > 0 {
				var sum float64
				for _, sample := range account.Samples {
					score, err := CapabilitySampleScore(sample)
					if err != nil {
						return nil, err
					}
					sum += score
				}
				value := sum / float64(len(account.Samples))
				daily = &value
				sums[account.AccountID] += value
				row.ScoredDays++
				row.ReviewedSamples += len(account.Samples)
			}
			if record.Day.Date > row.LatestDate {
				row.LatestDate, row.DailyScore, row.LatestSamples = record.Day.Date, daily, len(account.Samples)
				row.WindowEnd, row.CoverageComplete, row.Assessment = record.Day.WindowEnd, record.Day.Coverage.Complete, account.Assessment
			}
		}
	}
	result := make([]AccountCapabilityScoreSummary, 0, len(rows))
	for id, row := range rows {
		if row.ScoredDays > 0 {
			value := math.Round(sums[id]/float64(row.ScoredDays)*10) / 10
			row.AverageScore = &value
		}
		if row.DailyScore != nil {
			value := math.Round(*row.DailyScore*10) / 10
			row.DailyScore = &value
		}
		result = append(result, *row)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].AccountID < result[j].AccountID })
	return result, nil
}

func (s *AccountUsageService) GetCapabilityScoreUsage(ctx context.Context, id int64) (*UsageLog, error) {
	if s == nil || s.usageLogRepo == nil {
		return nil, fmt.Errorf("usage evidence storage is unavailable")
	}
	return s.usageLogRepo.GetByID(ctx, id)
}

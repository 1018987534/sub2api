package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const SettingKeyDataRetention = "data_retention_policy"
const DefaultDataRetentionDays = 30
const MaxDataRetentionDays = 3650

// DataRetentionSettings only applies to disposable operational data. Financial
// records, identities, balances, quotas and unfinished work are never targets.
type DataRetentionSettings struct {
	RetentionDays int `json:"retention_days"`
}

func LoadDataRetentionSettings(ctx context.Context, repo interface {
	GetValue(context.Context, string) (string, error)
}) (DataRetentionSettings, error) {
	out := DataRetentionSettings{RetentionDays: DefaultDataRetentionDays}
	if repo == nil {
		return out, nil
	}
	raw, err := repo.GetValue(ctx, SettingKeyDataRetention)
	if errors.Is(err, ErrSettingNotFound) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	var stored struct {
		RetentionDays *int `json:"retention_days"`
	}
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		return out, fmt.Errorf("invalid data retention policy: %w", err)
	}
	if stored.RetentionDays == nil {
		return out, errors.New("data retention policy is missing retention_days")
	}
	out.RetentionDays = *stored.RetentionDays
	if err := validateDataRetentionSettings(out); err != nil {
		return out, err
	}
	return out, nil
}

func validateDataRetentionSettings(v DataRetentionSettings) error {
	if v.RetentionDays < 1 || v.RetentionDays > MaxDataRetentionDays {
		return fmt.Errorf("retention_days must be an integer between 1 and %d", MaxDataRetentionDays)
	}
	return nil
}

func (s *SettingService) GetDataRetentionSettings(ctx context.Context) (DataRetentionSettings, error) {
	if s == nil {
		return DataRetentionSettings{}, errors.New("setting service is nil")
	}
	return LoadDataRetentionSettings(ctx, s.settingRepo)
}

func (s *SettingService) UpdateDataRetentionSettings(ctx context.Context, v DataRetentionSettings) (DataRetentionSettings, error) {
	if s == nil || s.settingRepo == nil {
		return v, errors.New("setting repository not initialized")
	}
	if err := validateDataRetentionSettings(v); err != nil {
		return v, err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return v, err
	}
	if err := s.settingRepo.Set(ctx, SettingKeyDataRetention, string(raw)); err != nil {
		return v, err
	}
	return v, nil
}

func DataRetentionCutoff(now time.Time, days int) time.Time {
	return now.UTC().Add(-time.Duration(days) * 24 * time.Hour)
}

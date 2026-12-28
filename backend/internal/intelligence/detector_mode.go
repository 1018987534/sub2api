package intelligence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

const detectorSettingKey = "intelligence_detector_mode"
const detectorLock = `SELECT pg_advisory_xact_lock_shared(hashtext('intelligence_detector_mode'))`

type DetectorMode struct {
	Detector string `json:"detector"`
	Version  int    `json:"version"`
}

func ValidDetector(value string) bool { return value == DetectorDubias || value == DetectorCandy }

func (m DetectorMode) Apply(c Config) Config {
	c.Detector, c.DetectorVersion = m.Detector, m.Version
	return c.ForExecution()
}

func (m DetectorMode) Matches(c Config) bool {
	return m.Detector == c.ForExecution().Detector && m.Version == c.DetectorVersion
}

type modeQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// One persisted switch covers every probe, including saved recovery episodes.
// No new schema or per-process cache can leave another instance on an old mode.
type SQLDetectorSettings struct{ DB *sql.DB }

func readDetectorMode(ctx context.Context, q modeQuery) (DetectorMode, error) {
	current := DetectorMode{Detector: DetectorDubias}
	var raw string
	err := q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=$1`, detectorSettingKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return current, nil
	}
	if err != nil {
		return DetectorMode{}, err
	}
	if json.Unmarshal([]byte(raw), &current) != nil || !ValidDetector(current.Detector) || current.Version < 0 {
		return DetectorMode{}, ErrInvalid
	}
	return current, nil
}

func (s *SQLDetectorSettings) Get(ctx context.Context) (DetectorMode, error) {
	return readDetectorMode(ctx, s.DB)
}

func (s *SQLDetectorSettings) Set(ctx context.Context, input DetectorMode) (DetectorMode, error) {
	if !ValidDetector(input.Detector) || input.Version < 0 {
		return DetectorMode{}, ErrInvalid
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return DetectorMode{}, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('intelligence_detector_mode'))`); err != nil {
		return DetectorMode{}, err
	}
	current, err := readDetectorMode(ctx, tx)
	if err != nil {
		return DetectorMode{}, err
	}
	if current.Version != input.Version {
		return DetectorMode{}, ErrConflict
	}
	if current.Detector == input.Detector {
		return current, tx.Commit()
	}
	current = DetectorMode{Detector: input.Detector, Version: current.Version + 1}
	raw, _ := json.Marshal(current)
	if _, err = tx.ExecContext(ctx, `INSERT INTO settings(key,value,updated_at) VALUES($1,$2,NOW()) ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value,updated_at=NOW()`, detectorSettingKey, string(raw)); err != nil {
		return DetectorMode{}, err
	}
	normalized := current.Apply(Config{})
	patch, _ := json.Marshal(map[string]any{"detector": current.Detector, "detector_version": current.Version, "prompt": normalized.Prompt, "match_mode": normalized.MatchMode, "expected": normalized.Expected})
	// Preserve all scheduling fields and leases: a paid old round must not overlap.
	for _, table := range []string{"intelligence_check_configs", "intelligence_check_model_configs"} {
		if _, err = tx.ExecContext(ctx, `UPDATE `+table+` SET config=config || $1::jsonb,version=version+1,updated_at=NOW()`, string(patch)); err != nil {
			return DetectorMode{}, err
		}
	}
	return current, tx.Commit()
}

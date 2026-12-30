package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDataRetentionSettings_DefaultAndPersistence(t *testing.T) {
	ctx := context.Background()
	repo := newRuntimeSettingRepoStub()
	svc := NewSettingService(repo, nil)
	got, err := svc.GetDataRetentionSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, 30, got.RetentionDays)
	for _, days := range []int{7, 30, 91, 3650, 1} {
		got, err = svc.UpdateDataRetentionSettings(ctx, DataRetentionSettings{RetentionDays: days})
		require.NoError(t, err)
		require.Equal(t, days, got.RetentionDays)
		fresh, err := NewSettingService(repo, nil).GetDataRetentionSettings(ctx)
		require.NoError(t, err)
		require.Equal(t, days, fresh.RetentionDays)
	}
	before := repo.values[SettingKeyDataRetention]
	for _, days := range []int{0, -1, 3651} {
		_, err := svc.UpdateDataRetentionSettings(ctx, DataRetentionSettings{RetentionDays: days})
		require.Error(t, err)
		require.Equal(t, before, repo.values[SettingKeyDataRetention])
	}
}
func TestDataRetentionSettings_CorruptionAndReadFailureAreNotDefaults(t *testing.T) {
	for _, raw := range []string{`null`, `{}`, `{"retention_days":null}`, `{"retention_days":0}`, `{"retention_days":1.5}`, `{"retention_days":"7"}`, `{broken`} {
		repo := newRuntimeSettingRepoStub()
		repo.values[SettingKeyDataRetention] = raw
		_, err := LoadDataRetentionSettings(context.Background(), repo)
		require.Error(t, err, raw)
	}
	repo := newRuntimeSettingRepoStub()
	repo.getValueFn = func(string) (string, error) { return "", errors.New("offline") }
	_, err := LoadDataRetentionSettings(context.Background(), repo)
	require.ErrorContains(t, err, "offline")
	repo = newRuntimeSettingRepoStub()
	repo.setFn = func(string, string) error { return errors.New("write failed") }
	_, err = NewSettingService(repo, nil).UpdateDataRetentionSettings(context.Background(), DataRetentionSettings{7})
	require.ErrorContains(t, err, "write failed")
	require.Empty(t, repo.values)
}
func TestDataRetentionWorker_PolicyFailureDoesNotDeleteAndFailureRetries(t *testing.T) {
	ctx := context.Background()
	repo := newRuntimeSettingRepoStub()
	now := time.Date(2026, 12, 29, 14, 30, 0, 0, time.UTC)
	calls := 0
	fail := true
	svc := &DashboardAggregationService{settingRepo: repo, unifiedCleanup: func(_ context.Context, at time.Time, days int) error {
		calls++
		require.Equal(t, now, at)
		require.Equal(t, 7, days)
		if fail {
			return errors.New("protective failure")
		}
		return nil
	}}
	repo.values[SettingKeyDataRetention] = `{"retention_days":null}`
	svc.maybeCleanupRetention(ctx, now)
	require.Zero(t, calls)
	repo.values[SettingKeyDataRetention] = `{"retention_days":7}`
	svc.maybeCleanupRetention(ctx, now)
	require.Equal(t, 1, calls)
	require.Nil(t, svc.lastRetentionCleanup.Load())
	fail = false
	svc.maybeCleanupRetention(ctx, now)
	require.Equal(t, 2, calls)
	require.Equal(t, now, svc.lastRetentionCleanup.Load())
	svc.maybeCleanupRetention(ctx, now.Add(time.Minute))
	require.Equal(t, 2, calls)
}
func TestDataRetentionCutoff_RollingHoursAcrossDST(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Paris")
	require.NoError(t, err)
	for _, now := range []time.Time{time.Date(2026, 3, 30, 12, 0, 0, 0, loc), time.Date(2026, 10, 26, 12, 0, 0, 0, loc)} {
		for _, days := range []int{7, 30} {
			cutoff := DataRetentionCutoff(now, days)
			require.Equal(t, time.Duration(days)*24*time.Hour, now.Sub(cutoff))
			require.Equal(t, time.UTC, cutoff.Location())
		}
	}
}

func TestDataRetentionBackfillCannotUseFutureRangeAsCleanupClock(t *testing.T) {
	before := time.Now().UTC()
	svc := NewDashboardAggregationService(&dashboardAggregationRepoTestStub{}, nil, nil)
	svc.settingRepo = newRuntimeSettingRepoStub()
	var cleanupAt time.Time
	svc.unifiedCleanup = func(_ context.Context, at time.Time, _ int) error { cleanupAt = at; return nil }
	future := before.AddDate(2, 0, 0)
	require.NoError(t, svc.backfillRange(context.Background(), future, future.Add(time.Hour)))
	require.False(t, cleanupAt.Before(before))
	require.False(t, cleanupAt.After(time.Now().UTC()))
}

type retentionModerationRepo struct {
	ContentModerationRepository
	calls       int
	hit, nonHit time.Time
}

func (r *retentionModerationRepo) CleanupExpiredLogs(_ context.Context, hit, nonHit time.Time) (*ContentModerationCleanupResult, error) {
	r.calls++
	r.hit = hit
	r.nonHit = nonHit
	return &ContentModerationCleanupResult{FinishedAt: time.Now()}, nil
}
func TestDataRetentionModerationUsesPolicyCeilingAndFailsClosed(t *testing.T) {
	settings := newRuntimeSettingRepoStub()
	settings.values[SettingKeyDataRetention] = `{"retention_days":7}`
	repo := &retentionModerationRepo{}
	svc := &ContentModerationService{repo: repo, settingRepo: settings}
	now := time.Now()
	svc.runCleanupOnce()
	require.Equal(t, 1, repo.calls)
	require.WithinDuration(t, now.Add(-7*24*time.Hour), repo.hit, time.Second)
	require.WithinDuration(t, now.Add(-3*24*time.Hour), repo.nonHit, time.Second)
	settings.values[SettingKeyDataRetention] = `{"retention_days":null}`
	svc.runCleanupOnce()
	require.Equal(t, 1, repo.calls)
}

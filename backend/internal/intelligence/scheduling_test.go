package intelligence

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type scheduledRunnerStore struct {
	runnerStore
	configs   []Config
	claimed   chan struct{}
	configErr error
	claimErr  error
}

func (s *scheduledRunnerStore) Configs(context.Context) ([]Config, error) {
	return s.configs, s.configErr
}

func (s *scheduledRunnerStore) Claim(ctx context.Context, key ProbeKey, manual bool) (*Claim, error) {
	if s.claimErr != nil {
		return nil, s.claimErr
	}
	claim, err := s.runnerStore.Claim(ctx, key, manual)
	if s.claimed != nil {
		s.claimed <- struct{}{}
	}
	return claim, err
}

func TestIntelligenceScheduledStartsSpreadAcrossMixedIntervals(t *testing.T) {
	s := &scheduledRunnerStore{configs: scheduledConfigs()}
	r := NewRunner(s, blockingProbe{}, nil)
	defer r.Stop()
	now := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }
	ctx := context.Background()
	require.NoError(t, r.tick(ctx))
	require.EqualValues(t, 1, s.claims.Load())
	for range 39 {
		now = now.Add(time.Second)
		require.NoError(t, r.tick(ctx))
	}
	require.EqualValues(t, 1, s.claims.Load(), "eleven checks at 5/10 minutes must not launch back-to-back")
	now = now.Add(time.Second)
	require.NoError(t, r.tick(ctx))
	require.EqualValues(t, 2, s.claims.Load())
	require.NoError(t, r.RunNow(ctx, ProbeKey{GroupID: 99}))
	require.EqualValues(t, 3, s.claims.Load(), "manual checks bypass automatic pacing")
	now = now.Add(40 * time.Second)
	require.NoError(t, r.tick(ctx))
	require.EqualValues(t, 4, s.claims.Load())
	now = now.Add(40 * time.Second)
	require.ErrorIs(t, r.tick(ctx), ErrConflict, "four in-flight requests remain the concurrency limit")
	require.EqualValues(t, 4, s.claims.Load())
}

func TestIntelligenceScheduledRefreshFailsClosedAndRecovers(t *testing.T) {
	s := &scheduledRunnerStore{configs: scheduledConfigs()}
	r := NewRunner(s, blockingProbe{}, nil)
	defer r.Stop()
	now := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }
	ctx := context.Background()
	require.NoError(t, r.tick(ctx))
	s.configErr = errors.New("fixture config read failure")
	now = now.Add(time.Minute)
	require.ErrorIs(t, r.tick(ctx), s.configErr)
	now = now.Add(time.Second)
	require.NoError(t, r.tick(ctx))
	require.EqualValues(t, 1, s.claims.Load(), "stale settings must not launch probes")
	s.configErr = nil
	now = now.Add(9 * time.Second)
	require.NoError(t, r.tick(ctx))
	require.EqualValues(t, 2, s.claims.Load())
	for i := range s.configs {
		s.configs[i].Enabled = false
	}
	now = now.Add(time.Minute)
	require.NoError(t, r.tick(ctx))
	require.EqualValues(t, 2, s.claims.Load(), "disabled checks do not contribute scheduled work")
}

func TestIntelligenceScheduledEmptyQueueDoesNotConsumeStart(t *testing.T) {
	s := &scheduledRunnerStore{configs: scheduledConfigs(), claimErr: ErrConflict}
	r := NewRunner(s, blockingProbe{}, nil)
	defer r.Stop()
	now := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }
	require.ErrorIs(t, r.tick(context.Background()), ErrConflict)
	s.claimErr = nil
	now = now.Add(time.Second)
	require.NoError(t, r.tick(context.Background()))
	require.EqualValues(t, 1, s.claims.Load(), "a newly due probe does not wait for a slot reserved by an empty poll")
}

func TestIntelligenceScheduledMonitorSwitchIsRefreshed(t *testing.T) {
	s := &scheduledRunnerStore{configs: scheduledConfigs()}
	enabled := true
	r := NewRunner(s, blockingProbe{}, func(context.Context) bool { return enabled })
	defer r.Stop()
	now := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }
	require.NoError(t, r.tick(context.Background()))
	enabled = false
	now = now.Add(40 * time.Second)
	require.NoError(t, r.tick(context.Background()))
	require.EqualValues(t, 1, s.claims.Load(), "the monitor switch still stops automatic paid calls")
	enabled = true
	now = now.Add(10 * time.Second)
	require.NoError(t, r.tick(context.Background()))
	require.EqualValues(t, 2, s.claims.Load())
}

func scheduledConfigs() []Config {
	configs := make([]Config, 11)
	for i := range configs {
		configs[i] = DefaultConfig(int64(i + 1))
		configs[i].Enabled = true
	}
	configs[10].IntervalMinutes = 5
	return configs
}

func TestIntelligenceScheduledRunnerDoesNotBurst(t *testing.T) {
	s := &scheduledRunnerStore{configs: scheduledConfigs(), claimed: make(chan struct{}, 4)}
	r := NewRunner(s, blockingProbe{}, nil)
	defer r.Stop()
	r.refreshReference = func(context.Context) error { return nil }
	r.Start()
	select {
	case <-s.claimed:
	case <-time.After(12 * time.Second):
		t.Fatal("scheduled probe did not start")
	}
	select {
	case <-s.claimed:
		t.Fatal("scheduled probes started in a batch")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestIntelligenceRecoveryRunnerStartsOnePerTick(t *testing.T) {
	s := &recoveryRunnerStore{}
	r := NewRecoveryRunner(s, recoveryBlockingProbe{}, func(context.Context) (Config, error) { return DefaultConfig(79), nil })
	defer r.Stop()
	require.NoError(t, r.tick(context.Background()))
	require.EqualValues(t, 1, s.claims.Load(), "simultaneously due recoveries must not fill the worker pool")
}

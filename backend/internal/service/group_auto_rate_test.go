package service

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type groupAutoRateRepoStub struct {
	called chan int64
	err    error
}

func (r *groupAutoRateRepoStub) SyncAutoRates(_ context.Context, groupID int64) ([]GroupAutoRateChange, error) {
	r.called <- groupID
	if r.err != nil {
		return nil, r.err
	}
	return []GroupAutoRateChange{{GroupID: 7, PreviousRate: 0.4, RateMultiplier: 0.5, MaxAccountRate: 0.35}}, nil
}

type groupAutoRateInvalidator struct{ groups []int64 }

func (*groupAutoRateInvalidator) InvalidateAuthCacheByKey(context.Context, string)   {}
func (*groupAutoRateInvalidator) InvalidateAuthCacheByUserID(context.Context, int64) {}
func (s *groupAutoRateInvalidator) InvalidateAuthCacheByGroupID(_ context.Context, id int64) {
	s.groups = append(s.groups, id)
}

func TestGroupAutoRateConfig(t *testing.T) {
	for _, platform := range []string{PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformGrok, PlatformAntigravity, PlatformDeepseek, PlatformKimi, PlatformZhipu} {
		filter, auto, margin, buffer := normalizeGroupProfitConfig(platform, false, true, 0.3, 0.05)
		require.False(t, filter, "auto pricing must not turn the scheduler gate on")
		require.True(t, auto, platform)
		require.Equal(t, 0.3, margin)
		require.Equal(t, 0.05, buffer)
		require.NoError(t, ValidateGroupProfitConfig(platform, filter, auto, margin, buffer))
	}
	for _, margin := range []float64{-0.1, 1, 0.99999, math.NaN(), math.Inf(1)} {
		require.Error(t, ValidateGroupProfitConfig(PlatformAnthropic, false, true, margin, 0))
	}
	require.Error(t, ValidateGroupProfitConfig(PlatformAnthropic, false, true, 0.9, 0.1))
	require.Error(t, ValidateGroupProfitConfig(PlatformComposite, false, true, 0.3, 0))
	filter, auto, margin, buffer := normalizeGroupProfitConfig(PlatformComposite, true, true, 0.3, 0.05)
	require.False(t, filter)
	require.False(t, auto)
	require.Zero(t, margin)
	require.Zero(t, buffer)
}

func TestGroupAutoRateRunOnceInvalidatesOnlyCommittedChanges(t *testing.T) {
	repo := &groupAutoRateRepoStub{called: make(chan int64, 2)}
	invalidator := &groupAutoRateInvalidator{}
	svc := NewGroupAutoRateService(repo, invalidator)
	defer svc.Stop()
	require.NoError(t, svc.RunOnce(context.Background()))
	require.Equal(t, int64(0), <-repo.called)
	require.Equal(t, []int64{7}, invalidator.groups)
	repo.err = errors.New("transaction rolled back")
	require.ErrorIs(t, svc.RunOnce(context.Background()), repo.err)
	require.Equal(t, []int64{7}, invalidator.groups)
}

func TestGroupAutoRateStartStopAndGatewayRole(t *testing.T) {
	repo := &groupAutoRateRepoStub{called: make(chan int64, 3)}
	svc := NewGroupAutoRateService(repo, nil)
	svc.Start()
	svc.Start()
	select {
	case <-repo.called:
	case <-time.After(2 * time.Second):
		t.Fatal("startup did not reconcile enabled groups")
	}
	svc.Stop()
	svc.Stop()
	svc.Start()
	require.Empty(t, repo.called, "stopped service must not restart")
	gateway := ProvideGroupAutoRateService(nil, nil, &config.Config{InstanceRole: config.InstanceRoleGateway})
	require.False(t, gateway.started)
	gateway.Stop()
}

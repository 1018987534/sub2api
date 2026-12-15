package service

import (
	"context"
	"errors"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestGroupAutoDisableAccountAdmission(t *testing.T) {
	future, past := time.Now().Add(time.Hour), time.Now().Add(-time.Hour)
	for _, tc := range []struct {
		name   string
		mutate func(*Account, *Group)
		usable bool
	}{
		{"active", func(*Account, *Group) {}, true},
		{"disabled", func(a *Account, _ *Group) { a.Status = StatusDisabled }, false},
		{"error", func(a *Account, _ *Group) { a.Status = StatusError }, false},
		{"scheduling off", func(a *Account, _ *Group) { a.Schedulable = false }, false},
		{"expired", func(a *Account, _ *Group) { a.ExpiresAt = &past; a.AutoPauseOnExpired = true }, false},
		{"expiry not enforced", func(a *Account, _ *Group) { a.ExpiresAt = &past; a.AutoPauseOnExpired = false }, true},
		{"rate limited", func(a *Account, _ *Group) { a.RateLimitResetAt = &future }, false},
		{"overloaded", func(a *Account, _ *Group) { a.OverloadUntil = &future }, false},
		{"temporary cooldown", func(a *Account, _ *Group) { a.TempUnschedulableUntil = &future }, false},
		{"cooldown recovered", func(a *Account, _ *Group) { a.TempUnschedulableUntil = &past }, true},
		{"quota exhausted", func(a *Account, _ *Group) { a.Extra = map[string]any{"quota_limit": 1.0, "quota_used": 1.0} }, false},
		{"other platform", func(a *Account, _ *Group) { a.Platform = PlatformOpenAI }, false},
		{"mixed antigravity", func(a *Account, g *Group) {
			g.Platform = PlatformGemini
			a.Platform = PlatformAntigravity
			a.Extra = map[string]any{"mixed_scheduling": true}
		}, true},
		{"oauth only", func(a *Account, g *Group) {
			g.Platform = PlatformOpenAI
			a.Platform = PlatformOpenAI
			g.RequireOAuthOnly = true
		}, false},
		{"privacy", func(a *Account, g *Group) {
			g.Platform = PlatformOpenAI
			a.Platform = PlatformOpenAI
			g.RequirePrivacySet = true
		}, false},
		{"composite", func(_ *Account, g *Group) { g.Platform = PlatformComposite }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &Group{Platform: PlatformDeepseek}
			a := Account{Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}
			tc.mutate(&a, g)
			require.Equal(t, tc.usable, GroupHasUsableAccount(g, []Account{a}))
		})
	}
	require.False(t, GroupHasUsableAccount(&Group{Platform: PlatformDeepseek}, nil))
	require.True(t, GroupHasUsableAccount(&Group{Platform: PlatformDeepseek}, []Account{{Status: StatusError}, {Platform: PlatformDeepseek, Status: StatusActive, Schedulable: true}}))
}

type autoDisableWorkerRepo struct {
	disableCalls, rateCalls int
	disableErr, rateErr     error
}

func (r *autoDisableWorkerRepo) AutoDisableEmptyGroups(context.Context, int64) ([]int64, error) {
	r.disableCalls++
	return []int64{11}, r.disableErr
}
func (r *autoDisableWorkerRepo) SyncAutoRates(context.Context, int64) ([]GroupAutoRateChange, error) {
	r.rateCalls++
	return nil, r.rateErr
}

func TestGroupAutoDisableWorkerInvalidatesOnlyCommittedChanges(t *testing.T) {
	r := &autoDisableWorkerRepo{}
	i := &groupAutoRateInvalidator{}
	s := NewGroupAutoDisableService(r, i)
	defer s.Stop()
	require.NoError(t, s.RunOnce(context.Background()))
	require.Equal(t, []int64{11}, i.groups)
	require.Equal(t, 1, r.disableCalls)
	require.Zero(t, r.rateCalls)
	r.disableErr = errors.New("disable transaction rollback")
	r.rateErr = nil
	require.ErrorIs(t, s.RunOnce(context.Background()), r.disableErr)
	require.Equal(t, []int64{11}, i.groups, "failed disable must not publish changes")
	require.Zero(t, r.rateCalls, "automatic disabling must never recalculate pricing")
	gateway := ProvideGroupAutoDisableService(nil, nil, &config.Config{InstanceRole: config.InstanceRoleGateway})
	require.False(t, gateway.started)
	gateway.Stop()
}

type autoDisableLifecycleRepo struct{ called chan struct{} }

func (r *autoDisableLifecycleRepo) AutoDisableEmptyGroups(context.Context, int64) ([]int64, error) {
	r.called <- struct{}{}
	return nil, nil
}
func TestGroupAutoDisableWorkerLifecycle(t *testing.T) {
	r := &autoDisableLifecycleRepo{called: make(chan struct{}, 2)}
	s := NewGroupAutoDisableService(r, nil)
	s.Start()
	s.Start()
	select {
	case <-r.called:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not check due groups on startup")
	}
	s.Stop()
	s.Stop()
	s.Start()
	require.Empty(t, r.called, "a stopped worker must not restart")
}

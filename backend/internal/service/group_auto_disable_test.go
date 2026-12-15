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
	checks              []GroupAutoDisableCheck
	observations        []*bool
	claimErr, recordErr error
}

func (r *autoDisableWorkerRepo) ClaimAutoDisableChecks(context.Context, int64) ([]GroupAutoDisableCheck, error) {
	return r.checks, r.claimErr
}
func (r *autoDisableWorkerRepo) RecordAutoDisableCheck(_ context.Context, _ GroupAutoDisableCheck, b *bool) ([]int64, error) {
	r.observations = append(r.observations, b)
	return []int64{11}, r.recordErr
}

type autoDisableProber struct {
	calls   []int64
	errors  map[int64]error
	success map[int64]bool
}

func (p *autoDisableProber) ProbeGroupAccount(_ context.Context, _ *Group, a *Account) (bool, error) {
	p.calls = append(p.calls, a.ID)
	return p.success[a.ID], p.errors[a.ID]
}
func TestGroupAutoDisableWorkerRealProbes(t *testing.T) {
	for _, tc := range []struct {
		name        string
		success     map[int64]bool
		errors      map[int64]error
		observation *bool
		calls       []int64
	}{
		{"first works", map[int64]bool{1: true}, nil, autoDisableBool(true), []int64{1}},
		{"second works", map[int64]bool{2: true}, nil, autoDisableBool(true), []int64{1, 2}},
		{"all upstream failed", nil, nil, autoDisableBool(false), []int64{1, 2}},
		{"local error inconclusive", nil, map[int64]error{1: errors.New("local setup")}, nil, []int64{1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &autoDisableWorkerRepo{checks: []GroupAutoDisableCheck{{Group: &Group{ID: 11, Platform: PlatformDeepseek}, Accounts: []Account{
				{ID: 1, Platform: PlatformDeepseek, Status: StatusActive, Schedulable: true}, {ID: 2, Platform: PlatformDeepseek, Status: StatusActive, Schedulable: true},
			}}}}
			p := &autoDisableProber{success: tc.success, errors: tc.errors}
			i := &groupAutoRateInvalidator{}
			s := NewGroupAutoDisableService(r, p, i)
			defer s.Stop()
			require.NoError(t, s.RunOnce(context.Background()))
			require.Equal(t, tc.calls, p.calls)
			require.Len(t, r.observations, 1)
			require.Equal(t, tc.observation, r.observations[0])
			require.Equal(t, []int64{11}, i.groups)
			r.recordErr = errors.New("transaction rollback")
			require.Error(t, s.RunOnce(context.Background()))
			require.Equal(t, []int64{11}, i.groups)
		})
	}
	gateway := ProvideGroupAutoDisableService(nil, nil, nil, &config.Config{InstanceRole: config.InstanceRoleGateway})
	require.False(t, gateway.started)
	gateway.Stop()
}
func autoDisableBool(b bool) *bool { return &b }

type autoDisableLifecycleRepo struct{ called chan struct{} }

func (r *autoDisableLifecycleRepo) ClaimAutoDisableChecks(context.Context, int64) ([]GroupAutoDisableCheck, error) {
	r.called <- struct{}{}
	return nil, nil
}
func (r *autoDisableLifecycleRepo) RecordAutoDisableCheck(context.Context, GroupAutoDisableCheck, *bool) ([]int64, error) {
	return nil, nil
}
func TestGroupAutoDisableWorkerLifecycle(t *testing.T) {
	r := &autoDisableLifecycleRepo{called: make(chan struct{}, 2)}
	s := NewGroupAutoDisableService(r, &autoDisableProber{}, nil)
	s.Start()
	s.Start()
	select {
	case <-r.called:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not start")
	}
	s.Stop()
	s.Stop()
	s.Start()
	require.Empty(t, r.called)
}

func TestGroupAutoDisableMediaOnlyIsInconclusive(t *testing.T) {
	p := &groupAutoDisableAccountProber{tests: &AccountTestService{}}
	for _, mapping := range []map[string]any{
		{"pictures": "gpt-image-2"},
		{"gpt-image-2": "gpt-image-2"},
	} {
		a := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": mapping}}
		ok, err := p.ProbeGroupAccount(context.Background(), &Group{Platform: PlatformOpenAI}, a)
		require.False(t, ok)
		require.ErrorContains(t, err, "no safe text model")
	}
}

type cancelAutoDisableProber struct{}

func (cancelAutoDisableProber) ProbeGroupAccount(ctx context.Context, _ *Group, _ *Account) (bool, error) {
	<-ctx.Done()
	return false, ctx.Err()
}
func TestGroupAutoDisableCancelledRoundDoesNotWrite(t *testing.T) {
	r := &autoDisableWorkerRepo{checks: []GroupAutoDisableCheck{{Group: &Group{ID: 11, Platform: PlatformDeepseek}, Accounts: []Account{{ID: 1, Platform: PlatformDeepseek, Status: StatusActive, Schedulable: true}}}}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	s := NewGroupAutoDisableService(r, cancelAutoDisableProber{}, nil)
	defer s.Stop()
	require.ErrorIs(t, s.RunOnce(ctx), context.DeadlineExceeded)
	require.Empty(t, r.observations)
}

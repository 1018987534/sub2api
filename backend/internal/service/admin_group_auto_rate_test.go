//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type adminAutoRateRepo struct {
	GroupRepository
	group *Group
	calls []int64
}

func (r *adminAutoRateRepo) GetByID(context.Context, int64) (*Group, error) {
	value := *r.group
	return &value, nil
}
func (r *adminAutoRateRepo) GetByIDLite(context.Context, int64) (*Group, error) {
	return r.group, nil
}
func (r *adminAutoRateRepo) Update(_ context.Context, group *Group) error {
	r.group = group
	return nil
}
func (r *adminAutoRateRepo) SyncAutoRates(_ context.Context, id int64) ([]GroupAutoRateChange, error) {
	r.calls = append(r.calls, id)
	r.group.RateMultiplier = 0.5
	return []GroupAutoRateChange{{GroupID: id, RateMultiplier: 0.5}}, nil
}

func TestAdminGroupAutoRatePartialUpdate(t *testing.T) {
	repo := &adminAutoRateRepo{group: &Group{ID: 7, Name: "KIRO", Platform: PlatformAnthropic, RateMultiplier: 0.4, AutoRateEnabled: true, ProfitMinMargin: 0.3}}
	svc := &adminServiceImpl{groupRepo: repo}
	group, err := svc.UpdateGroup(context.Background(), 7, &UpdateGroupInput{Name: "KIRO正价"})
	require.NoError(t, err)
	require.True(t, group.AutoRateEnabled, "omitted flag must preserve auto mode")
	require.False(t, group.ProfitControlEnabled)
	require.Equal(t, 0.5, group.RateMultiplier, "save response must contain the recalculated price")
	require.Equal(t, []int64{7}, repo.calls)

	off := false
	rate := 0.42
	group, err = svc.UpdateGroup(context.Background(), 7, &UpdateGroupInput{AutoRateEnabled: &off, RateMultiplier: &rate})
	require.NoError(t, err)
	require.False(t, group.AutoRateEnabled)
	require.Equal(t, rate, group.RateMultiplier)
	require.Len(t, repo.calls, 1, "disabled group must not recalculate")
}

func TestAdminGroupAutoRateValidatesWithoutProfitGate(t *testing.T) {
	repo := &adminAutoRateRepo{group: &Group{ID: 7, Platform: PlatformDeepseek, AutoRateEnabled: true, ProfitMinMargin: 0.3}}
	svc := &adminServiceImpl{groupRepo: repo}
	margin := 1.0
	_, err := svc.UpdateGroup(context.Background(), 7, &UpdateGroupInput{ProfitMinMargin: &margin})
	require.Error(t, err)
	require.Empty(t, repo.calls)
	require.Equal(t, 0.3, repo.group.ProfitMinMargin, "invalid save must not mutate the stored group")
}

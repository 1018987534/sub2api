//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type adminAutoDisableRepo struct {
	adminAutoRateRepo
	checked []int64
}

func (r *adminAutoDisableRepo) AutoDisableEmptyGroups(_ context.Context, id int64) ([]int64, error) {
	r.checked = append(r.checked, id)
	return nil, nil
}

func TestAdminGroupAutoDisablePartialUpdateAndReenable(t *testing.T) {
	r := &adminAutoDisableRepo{adminAutoRateRepo: adminAutoRateRepo{group: &Group{ID: 7, Name: "DeepSeek", Platform: PlatformDeepseek, Status: StatusActive, RateMultiplier: 1, AutoDisableEnabled: true}}}
	s := &adminServiceImpl{groupRepo: r}
	g, err := s.UpdateGroup(context.Background(), 7, &UpdateGroupInput{Name: "renamed"})
	require.NoError(t, err)
	require.True(t, g.AutoDisableEnabled)
	require.False(t, g.ResetAutoDisableCheck)
	require.Empty(t, r.checked, "saving a group must not block on network probes")
	require.Empty(t, r.calls, "automatic disabling must not change automatic pricing")
	off := false
	g, err = s.UpdateGroup(context.Background(), 7, &UpdateGroupInput{AutoDisableEnabled: &off})
	require.NoError(t, err)
	require.False(t, g.AutoDisableEnabled)
	require.True(t, g.ResetAutoDisableCheck)
	require.Empty(t, r.checked)
	r.group.Status = "inactive"
	on := true
	g, err = s.UpdateGroup(context.Background(), 7, &UpdateGroupInput{AutoDisableEnabled: &on})
	require.NoError(t, err)
	require.Equal(t, "inactive", g.Status)
	require.Empty(t, r.checked, "turning on monitoring must not enable the group")
	g, err = s.UpdateGroup(context.Background(), 7, &UpdateGroupInput{Status: StatusActive})
	require.NoError(t, err)
	require.True(t, g.ResetAutoDisableCheck)
	require.Empty(t, r.checked)
}

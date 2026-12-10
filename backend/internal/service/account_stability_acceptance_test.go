package service

import (
	"context"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestAccountStabilityAcceptance(t *testing.T) {
	repo := &fastPoolPrioritySettingsRepo{}
	control := NewSettingService(repo, nil)
	saved, err := control.UpdateFastPoolPrioritySettings(context.Background(), FastPoolPriorityMode("stability"), nil, FastPoolPriorityMode("stability"))
	require.NoError(t, err)
	require.Equal(t, FastPoolPriorityMode("stability"), saved.Mode)
	reloaded, err := NewSettingService(repo, nil).GetFastPoolPrioritySettings(context.Background())
	require.NoError(t, err)
	require.Equal(t, saved, reloaded)
}

package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStatelessUpstreamModelsContract(t *testing.T) {
	for _, platform := range []string{PlatformOpenAI, PlatformAnthropic, PlatformGemini, PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepseek, PlatformMiniMax} {
		t.Run(platform, func(t *testing.T) {
			repo := &liveModelsRepo{accounts: []Account{liveAccount(1, platform, true)}, groups: map[int64]int64{1: 9}}
			calls := 0
			gateway, syncer := liveGateway(repo, func(context.Context, *Account) ([]string, []string, error) {
				calls++
				return []string{fmt.Sprintf("new-%d", calls)}, nil, nil
			})
			defer syncer.Stop()
			before, err := repo.GetByID(context.Background(), 1)
			require.NoError(t, err)
			unknown := before.IsModelSupported("not-listed-upstream-future-model")
			groupID := int64(9)
			first := gateway.GetAvailableModels(context.Background(), &groupID, platform)
			second := gateway.GetAvailableModels(context.Background(), &groupID, platform)
			after, err := repo.GetByID(context.Background(), 1)
			require.NoError(t, err)
			t.Logf("platform=%s unlisted_schedulable=%v query1=%v query2=%v upstream_calls=%d persistent_writes=%d", platform, unknown, first, second, calls, repo.writes)
			require.True(t, unknown, "generation must not depend on a local or previously fetched model directory")
			require.Equal(t, []string{"alias", "new-1"}, first)
			require.Equal(t, []string{"alias", "new-2"}, second)
			require.Equal(t, 2, calls)
			require.Zero(t, repo.writes, "listing must not save an upstream model directory")
			require.Equal(t, before.Credentials, after.Credentials)
			require.Equal(t, before.Extra, after.Extra)
		})
	}
}

func TestStatelessUpstreamModelsFailureDoesNotResurrectCatalog(t *testing.T) {
	repo := &liveModelsRepo{accounts: []Account{liveAccount(1, PlatformAnthropic, true)}, groups: map[int64]int64{1: 9}}
	repo.accounts[0].Credentials["model_mapping"] = map[string]any{"stale-model": "stale-model"}
	gateway, syncer := liveGateway(repo, func(context.Context, *Account) ([]string, []string, error) {
		return nil, nil, errors.New("fixture upstream unavailable")
	})
	defer syncer.Stop()
	groupID := int64(9)
	models := gateway.GetAvailableModels(context.Background(), &groupID, PlatformAnthropic)
	t.Logf("failed_upstream models=%v non_nil=%v persistent_writes=%d unlisted_schedulable=%v", models, models != nil, repo.writes, repo.accounts[0].IsModelSupported("new-model"))
	require.NotNil(t, models, "a failed live directory must not request hardcoded default models")
	require.Empty(t, models)
	require.Zero(t, repo.writes)
	require.True(t, repo.accounts[0].IsModelSupported("new-model"))
}

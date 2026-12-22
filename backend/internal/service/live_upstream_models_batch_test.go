//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLiveUpstreamModelsBatchImageCatalog(t *testing.T) {
	public, _, _, _, _ := newTestBatchImagePublicService(true)
	groupID := int64(9)
	public.GroupRepo = &publicBatchImageGroupRepo{groups: map[int64]*Group{groupID: {ID: groupID, Platform: PlatformGemini, RateMultiplier: 1, AllowImageGeneration: true, AllowBatchImageGeneration: true, BatchImageDiscountMultiplier: .5, BatchImageHoldMultiplier: .6}}}
	repo := &liveModelsRepo{accounts: []Account{liveAccount(1, PlatformGemini, true)}, groups: map[int64]int64{1: groupID}}
	public.AccountRepo = repo
	calls := 0
	_, syncer := liveGateway(repo, func(context.Context, *Account) ([]string, []string, error) {
		calls++
		return []string{"gemini-2.5-flash-image"}, nil, nil
	})
	defer syncer.Stop()
	_, err := syncer.Sync(context.Background(), 1, true)
	require.NoError(t, err)
	models, err := public.ListModels(context.Background(), BatchImageOwner{UserID: 11, APIKeyID: 22, GroupID: &groupID})
	require.NoError(t, err)
	require.Len(t, models.Data, 2)
	for _, model := range models.Data {
		require.Equal(t, "gemini-2.5-flash-image", model.ID)
	}
	require.Equal(t, 1, calls, "shared account is queried once across image providers")
}

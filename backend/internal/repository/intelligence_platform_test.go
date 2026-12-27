package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestIntelligencePlatformReceiptWorksAcrossGatewaysAndExpires(t *testing.T) {
	mr := miniredis.RunT(t)
	first := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	second := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = first.Close(); _ = second.Close() })
	writer := NewGatewayCache(first).(service.IntelligenceRequestCache)
	reader := NewGatewayCache(second).(service.IntelligenceRequestCache)
	ctx := context.Background()
	raw := []byte("routing receipt without credentials")
	require.NoError(t, writer.PutIntelligenceRequest(ctx, "fixture", raw, time.Minute))
	got, err := reader.TakeIntelligenceRequest(ctx, "fixture")
	require.NoError(t, err)
	require.Equal(t, raw, got)
	_, err = writer.TakeIntelligenceRequest(ctx, "fixture")
	require.ErrorIs(t, err, redis.Nil)
	require.NoError(t, writer.PutIntelligenceRequest(ctx, "expired", raw, time.Second))
	mr.FastForward(2 * time.Second)
	_, err = reader.TakeIntelligenceRequest(ctx, "expired")
	require.ErrorIs(t, err, redis.Nil)
}

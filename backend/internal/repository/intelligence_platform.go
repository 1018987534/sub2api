package repository

import (
	"context"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

var _ service.IntelligenceRequestCache = (*gatewayCache)(nil)

func (c *gatewayCache) PutIntelligenceRequest(ctx context.Context, token string, raw []byte, ttl time.Duration) error {
	return c.rdb.Set(ctx, "intelligence:request:v1:"+token, raw, ttl).Err()
}

func (c *gatewayCache) TakeIntelligenceRequest(ctx context.Context, token string) ([]byte, error) {
	return c.rdb.GetDel(ctx, "intelligence:request:v1:"+token).Bytes()
}

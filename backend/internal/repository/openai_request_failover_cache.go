package repository

import (
	"context"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

const openAIRequestFailoverPrefix = "openai_request_failover:"

var _ service.OpenAIRequestFailoverCache = (*gatewayCache)(nil)

func (c *gatewayCache) GetOpenAIRequestFailedAccounts(ctx context.Context, key string) ([]int64, error) {
	var members *redis.StringSliceCmd
	_, err := c.rdb.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		members = pipe.SMembers(ctx, openAIRequestFailoverPrefix+key)
		pipe.PExpire(ctx, openAIRequestFailoverPrefix+key, 30*time.Minute)
		return nil
	})
	if err != nil {
		return nil, err
	}
	values := members.Val()
	ids := make([]int64, 0, len(values))
	for _, value := range values {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return nil, err
		}
		if id > 0 {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (c *gatewayCache) AddOpenAIRequestFailedAccount(ctx context.Context, key string, accountID int64, ttl time.Duration) error {
	_, err := c.ClaimOpenAIRequestAccount(ctx, key, accountID, ttl)
	return err
}

func (c *gatewayCache) ClaimOpenAIRequestAccount(ctx context.Context, key string, accountID int64, ttl time.Duration) (bool, error) {
	var added *redis.IntCmd
	_, err := c.rdb.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		added = pipe.SAdd(ctx, openAIRequestFailoverPrefix+key, accountID)
		pipe.PExpire(ctx, openAIRequestFailoverPrefix+key, ttl)
		return nil
	})
	if err != nil {
		return false, err
	}
	return added.Val() == 1, nil
}

func (c *gatewayCache) ReleaseOpenAIRequestAccount(ctx context.Context, key string, accountID int64) error {
	return c.rdb.SRem(ctx, openAIRequestFailoverPrefix+key, accountID).Err()
}

func (c *gatewayCache) ClearOpenAIRequestFailedAccounts(ctx context.Context, key string) error {
	return c.rdb.Del(ctx, openAIRequestFailoverPrefix+key).Err()
}

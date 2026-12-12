package repository

import (
	"context"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

const (
	// Older instances mixed reservations and failures. Treat their entries as
	// outstanding until they expire, without extending them on a read.
	openAIRequestFailoverPrefix = "openai_request_failover:"
	openAIRequestHistoryPrefix  = "openai_request_history:"
	openAIRequestClaimPrefix    = "openai_request_claim:"
)

var _ service.OpenAIRequestFailoverCache = (*gatewayCache)(nil)

func (c *gatewayCache) GetOpenAIRequestFailedAccounts(ctx context.Context, key string) ([]int64, error) {
	values, err := c.rdb.SMembers(ctx, openAIRequestHistoryPrefix+key).Result()
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(values))
	for _, v := range values {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, err
		}
		if id > 0 {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

var claimOpenAIRequest = redis.NewScript(`
if redis.call('SISMEMBER', KEYS[1], ARGV[1]) == 1 then return 0 end
if redis.call('SET', KEYS[2], ARGV[2], 'NX', 'PX', ARGV[3]) then return 1 end
return 0
`)

func openAIClaimKey(key string, id int64) string {
	return openAIRequestClaimPrefix + key + ":" + strconv.FormatInt(id, 10)
}

func (c *gatewayCache) ClaimOpenAIRequestAccount(ctx context.Context, key string, id int64, owner string, ttl time.Duration) (bool, error) {
	return claimOpenAIRequest.Run(ctx, c.rdb, []string{openAIRequestFailoverPrefix + key, openAIClaimKey(key, id)}, id, owner, ttl.Milliseconds()).Bool()
}

var finishOpenAIRequest = redis.NewScript(`
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 0 end
if ARGV[2] == '1' then
  redis.call('SADD', KEYS[2], ARGV[3])
  redis.call('PEXPIRE', KEYS[2], ARGV[4])
end
return redis.call('DEL', KEYS[1])
`)

func (c *gatewayCache) FinishOpenAIRequestAccount(ctx context.Context, key string, id int64, owner string, failed bool, ttl time.Duration) error {
	return finishOpenAIRequest.Run(ctx, c.rdb, []string{openAIClaimKey(key, id), openAIRequestHistoryPrefix + key}, owner, failed, id, ttl.Milliseconds()).Err()
}

func (c *gatewayCache) ClearOpenAIRequestFailedAccounts(ctx context.Context, key string) error {
	// Success must not clear an unrelated concurrent owner's claim.
	return c.rdb.Del(ctx, openAIRequestHistoryPrefix+key).Err()
}

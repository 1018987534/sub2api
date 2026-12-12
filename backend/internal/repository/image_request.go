package repository

import (
	"context"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

const imageRequestPrefix = "image_request:"

var _ service.ImageRequestStore = (*gatewayCache)(nil)

// Read and claim atomically. During a rolling upgrade respect a previous
// version's pending attempt without extending that version's exclusion TTL.
var claimImage = redis.NewScript(`
local prior = redis.call('GET', KEYS[1])
local left = 0
if prior then
  left = redis.call('PTTL', KEYS[1])
  if string.sub(prior, 1, 6) ~= 'retry:' then return {prior, left} end
end
if redis.call('EXISTS', KEYS[2]) == 1 then
  return {'uncertain:', redis.call('PTTL', KEYS[2])}
end
redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[2])
return {prior or '', left}
`)

func (c *gatewayCache) ClaimImageRequest(ctx context.Context, key, legacyKey, claim string, ttl time.Duration) (string, time.Duration, error) {
	values, err := claimImage.Run(ctx, c.rdb, []string{imageRequestPrefix + key, openAIRequestFailoverPrefix + legacyKey}, claim, ttl.Milliseconds()).Slice()
	if err != nil {
		return "", 0, err
	}
	return values[0].(string), time.Duration(values[1].(int64)) * time.Millisecond, nil
}

var transitionImage = redis.NewScript(`
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 0 end
if ARGV[2] == '' then return redis.call('DEL', KEYS[1]) end
redis.call('SET', KEYS[1], ARGV[2], 'PX', ARGV[3])
return 1
`)

func (c *gatewayCache) TransitionImageRequest(ctx context.Context, key, claim, next string, ttl time.Duration) (bool, error) {
	return transitionImage.Run(ctx, c.rdb, []string{imageRequestPrefix + key}, claim, next, ttl.Milliseconds()).Bool()
}

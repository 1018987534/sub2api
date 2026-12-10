package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

var _ service.AccountStabilityCache = (*firstTokenLatencyStatsCache)(nil)

var recordAccountStabilityScript = redis.NewScript(`
local outcome=tonumber(ARGV[3])
local previous=tonumber(redis.call("HGET",KEYS[4],ARGV[2]))
-- Failure is final. Duplicate callbacks do not inflate the denominator.
if previous==2 or previous==outcome or (previous==1 and outcome==3) then return 0 end
if previous then redis.call("ZREM",KEYS[previous],ARGV[2]) end
local cutoff=tonumber(ARGV[1])-86400000
local expired=redis.call("ZRANGEBYSCORE",KEYS[5],"-inf",cutoff)
for _,id in ipairs(expired) do redis.call("HDEL",KEYS[4],id) end
for i=1,3 do redis.call("ZREMRANGEBYSCORE",KEYS[i],"-inf",cutoff) end
redis.call("ZREMRANGEBYSCORE",KEYS[5],"-inf",cutoff)
redis.call("HSET",KEYS[4],ARGV[2],outcome)
redis.call("ZADD",KEYS[5],ARGV[1],ARGV[2])
redis.call("ZADD",KEYS[outcome],ARGV[1],ARGV[2])
for i=1,5 do redis.call("EXPIRE",KEYS[i],93600) end
return 1
`)

// One snapshot per account: a correction cannot be counted in both outcomes.
var readAccountStabilityScript = redis.NewScript(`
local counts = {}
for _,low in ipairs({ARGV[1],ARGV[2]}) do
  for i=1,3 do
    table.insert(counts,redis.call("ZCOUNT",KEYS[i],low,ARGV[3]))
  end
end
return counts
`)

func accountStabilityKeys(id int64) []string {
	prefix := fmt.Sprintf("account_stability:{%d}:", id)
	return []string{prefix + "success", prefix + "failure", prefix + "excluded", prefix + "seen", prefix + "time"}
}
func (c *firstTokenLatencyStatsCache) RecordAccountStability(ctx context.Context, id int64, token string, outcome service.AccountStabilityOutcome) error {
	if id <= 0 || token == "" {
		return fmt.Errorf("invalid stability sample identity")
	}
	index := 0
	switch outcome {
	case service.AccountStabilitySuccess:
		index = 1
	case service.AccountStabilityFailure:
		index = 2
	case service.AccountStabilityExcluded:
		index = 3
	default:
		return fmt.Errorf("invalid stability outcome")
	}
	return recordAccountStabilityScript.Run(ctx, c.rdb, accountStabilityKeys(id), time.Now().UnixMilli(), token, index).Err()
}
func (c *firstTokenLatencyStatsCache) GetAccountStabilityBatch(ctx context.Context, ids []int64) (map[int64]service.AccountStabilityStats, error) {
	result := make(map[int64]service.AccountStabilityStats, len(ids))
	pending := make(map[int64]*redis.Cmd, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	now := time.Now()
	_, err := c.rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for _, id := range ids {
			if id <= 0 || pending[id] != nil {
				continue
			}
			keys := accountStabilityKeys(id)
			low6 := fmt.Sprint("(", now.Add(-6*time.Hour).UnixMilli())
			low24 := fmt.Sprint("(", now.Add(-24*time.Hour).UnixMilli())
			high := fmt.Sprint(now.UnixMilli())
			pending[id] = readAccountStabilityScript.Eval(ctx, pipe, keys[:3], low6, low24, high)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for id, cmd := range pending {
		counts, err := cmd.Int64Slice()
		if err != nil {
			return nil, err
		}
		stat := service.AccountStabilityStats{SuccessCount: counts[0], FailureCount: counts[1], ExcludedCount: counts[2], WindowHours: 6}
		if !stat.Reliable() {
			stat = service.AccountStabilityStats{SuccessCount: counts[3], FailureCount: counts[4], ExcludedCount: counts[5], WindowHours: 24}
		}
		result[id] = stat
	}
	return result, nil
}

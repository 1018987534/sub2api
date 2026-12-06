package repository

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const inferenceHealthPrefix = "scheduler:inference_health:"
const inferenceHealthDue = inferenceHealthPrefix + "due"
const inferenceHealthTTL = 30 * time.Minute

// Generations and expiring leases fence late completions. Time alone never
// closes an open circuit; two completed inference probes are required.
var inferenceHealthUpdate = redis.NewScript(`
local key,idx,due,dedupe=KEYS[1],KEYS[2],KEYS[3],KEYS[4]
local clock=redis.call('TIME')
local now=tonumber(clock[1])*1000+math.floor(tonumber(clock[2])/1000)
local event=ARGV[1]
local ttl=tonumber(ARGV[2])
local function finish()
 redis.call('PEXPIRE',key,ttl);redis.call('SADD',idx,key);redis.call('PEXPIRE',idx,ttl)
 return redis.call('HGETALL',key)
end
if event=='failure' then
 if redis.call('EXISTS',key)==0 and redis.call('SCARD',idx)>=128 then
  for _,old in ipairs(redis.call('SMEMBERS',idx)) do if redis.call('EXISTS',old)==0 then redis.call('SREM',idx,old) end end
  if redis.call('SCARD',idx)>=128 then return redis.error_reply('inference health dimension limit') end
 end
 if redis.call('SET',dedupe,'1','NX','PX',ttl)==false then return redis.call('HGETALL',key) end
 local count=redis.call('HINCRBY',key,'failure_streak',1)
 redis.call('HSET',key,'account_id',ARGV[3],'model',ARGV[4],'protocol',ARGV[5],'status_code',ARGV[6],'last_failure_at',now)
 if count==2 then redis.call('HSET',key,'block_until',now+10000) end
 if count>=3 then
  local delay=math.max(60000,math.min(300000,tonumber(ARGV[8]) or 0))
  redis.call('HSET',key,'open','1','generation',ARGV[7],'recovery_successes','0','lease_token','','lease_until','0','next_probe_at',now+delay,'block_until',now+delay)
  redis.call('ZADD',due,now+delay,key)
 end
 return finish()
end
if event=='success' then
 if redis.call('EXISTS',key)==0 then return {} end
 if redis.call('HGET',key,'open')~='1' then redis.call('HSET',key,'failure_streak','0','block_until','0','last_success_at',now) end
 return finish()
end
if event=='complete' then
 if redis.call('HGET',key,'generation')~=ARGV[7] or redis.call('HGET',key,'lease_token')~=ARGV[9] or tonumber(redis.call('HGET',key,'lease_until') or '0')<=now then return {} end
 redis.call('HSET',key,'lease_token','','lease_until','0')
 if ARGV[10]=='success' then
  local successes=redis.call('HINCRBY',key,'recovery_successes',1)
  redis.call('HSET',key,'last_success_at',now)
  if successes>=2 then
   redis.call('HSET',key,'open','0','failure_streak','0','block_until','0','next_probe_at','0','retry_step','0')
   redis.call('ZREM',due,key)
   return finish()
  end
  redis.call('HSET',key,'next_probe_at',now+10000)
  redis.call('ZADD',due,now+10000,key)
 else
  local step=tonumber(redis.call('HGET',key,'retry_step') or '0')
  if ARGV[10]=='failure' then step=step+1;redis.call('HSET',key,'recovery_successes','0','retry_step',step,'last_failure_at',now) end
  local delay=60000
  if step==1 then delay=120000 elseif step>=2 then delay=300000 end
  redis.call('HSET',key,'next_probe_at',now+delay)
  redis.call('ZADD',due,now+delay,key)
 end
 return finish()
end
return redis.error_reply('invalid health event')
`)

var inferenceHealthClaim = redis.NewScript(`
local clock=redis.call('TIME');local now=tonumber(clock[1])*1000+math.floor(tonumber(clock[2])/1000)
local key=KEYS[2]
if redis.call('HGET',key,'open')~='1' then redis.call('ZREM',KEYS[1],key);return {} end
local scheduled=tonumber(redis.call('ZSCORE',KEYS[1],key) or '-1')
if scheduled<0 or scheduled>now then return {} end
local until_ms=now+tonumber(ARGV[1])
redis.call('HSET',key,'lease_token',ARGV[2],'lease_until',until_ms)
redis.call('ZADD',KEYS[1],until_ms,key)
return redis.call('HGETALL',key)
`)

func inferenceHealthKeys(k service.InferenceHealthKey) (string, string) {
	digest := sha256.Sum256([]byte(k.Model + "\x00" + k.Protocol))
	return fmt.Sprintf("%sstate:%d:%x", inferenceHealthPrefix, k.AccountID, digest[:16]), fmt.Sprintf("%saccount:%d", inferenceHealthPrefix, k.AccountID)
}

func parseInferenceHealth(raw any) service.InferenceHealthState {
	values, _ := raw.([]interface{})
	m := map[string]string{}
	for i := 0; i+1 < len(values); i += 2 {
		m[fmt.Sprint(values[i])] = fmt.Sprint(values[i+1])
	}
	number := func(k string) int64 { n, _ := strconv.ParseInt(m[k], 10, 64); return n }
	stamp := func(k string) time.Time {
		n := number(k)
		if n <= 0 {
			return time.Time{}
		}
		return time.UnixMilli(n)
	}
	return service.InferenceHealthState{InferenceHealthKey: service.InferenceHealthKey{AccountID: number("account_id"), Model: m["model"], Protocol: m["protocol"]}, FailureStreak: int(number("failure_streak")), StatusCode: int(number("status_code")), Open: m["open"] == "1", BlockUntil: stamp("block_until"), NextProbeAt: stamp("next_probe_at"), LastFailureAt: stamp("last_failure_at"), LastSuccessAt: stamp("last_success_at"), Generation: m["generation"], LeaseToken: m["lease_token"], RecoverySuccesses: int(number("recovery_successes"))}
}

func (c *firstTokenLatencyStatsCache) updateInferenceHealth(ctx context.Context, k service.InferenceHealthKey, event, id string, status int, retry time.Duration, generation, lease, outcome string) (service.InferenceHealthState, error) {
	if k.AccountID <= 0 || strings.TrimSpace(k.Model) == "" || len(k.Model) > 512 || (k.Protocol != "responses" && k.Protocol != "chat_completions" && k.Protocol != "messages") {
		return service.InferenceHealthState{}, fmt.Errorf("invalid inference health dimension")
	}
	key, idx := inferenceHealthKeys(k)
	dedupe := sha256.Sum256([]byte(key + "\x00" + id))
	raw, err := inferenceHealthUpdate.Run(ctx, c.rdb, []string{key, idx, inferenceHealthDue, fmt.Sprintf("%sdedupe:%x", inferenceHealthPrefix, dedupe[:16])}, event, inferenceHealthTTL.Milliseconds(), k.AccountID, k.Model, k.Protocol, status, generation, retry.Milliseconds(), lease, outcome).Result()
	return parseInferenceHealth(raw), err
}

func (c *firstTokenLatencyStatsCache) RecordInferenceFailure(ctx context.Context, k service.InferenceHealthKey, id string, status int, retry time.Duration) (service.InferenceHealthState, error) {
	return c.updateInferenceHealth(ctx, k, "failure", id, status, retry, uuid.NewString(), "", "")
}
func (c *firstTokenLatencyStatsCache) RecordInferenceSuccess(ctx context.Context, k service.InferenceHealthKey) error {
	_, err := c.updateInferenceHealth(ctx, k, "success", "", 0, 0, "", "", "")
	return err
}
func (c *firstTokenLatencyStatsCache) CompleteInferenceHealthProbe(ctx context.Context, claim service.InferenceHealthState, outcome string) (service.InferenceHealthState, error) {
	return c.updateInferenceHealth(ctx, claim.InferenceHealthKey, "complete", "", 0, 0, claim.Generation, claim.LeaseToken, outcome)
}

func (c *firstTokenLatencyStatsCache) GetInferenceHealth(ctx context.Context, ids []int64) (map[int64][]service.InferenceHealthState, error) {
	result := make(map[int64][]service.InferenceHealthState, len(ids))
	pipe := c.rdb.Pipeline()
	commands := map[int64]*redis.StringSliceCmd{}
	for _, id := range ids {
		if id > 0 {
			commands[id] = pipe.SMembers(ctx, fmt.Sprintf("%saccount:%d", inferenceHealthPrefix, id))
		}
	}
	if len(commands) == 0 {
		return result, nil
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	pipe = c.rdb.Pipeline()
	reads := map[int64][]*redis.MapStringStringCmd{}
	for id, cmd := range commands {
		keys, err := cmd.Result()
		if err != nil {
			return nil, err
		}
		for _, key := range keys {
			reads[id] = append(reads[id], pipe.HGetAll(ctx, key))
		}
	}
	if len(reads) == 0 {
		return result, nil
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	for id, cmds := range reads {
		for _, cmd := range cmds {
			m, err := cmd.Result()
			if err != nil {
				return nil, err
			}
			values := make([]interface{}, 0, len(m)*2)
			for k, v := range m {
				values = append(values, k, v)
			}
			state := parseInferenceHealth(values)
			if state.AccountID > 0 {
				result[id] = append(result[id], state)
			}
		}
	}
	return result, nil
}

func (c *firstTokenLatencyStatsCache) ClaimInferenceHealthProbes(ctx context.Context, limit int, lease time.Duration) ([]service.InferenceHealthState, error) {
	if limit < 1 || limit > 8 || lease <= 0 {
		return nil, fmt.Errorf("invalid health probe claim")
	}
	now, err := c.rdb.Time(ctx).Result()
	if err != nil {
		return nil, err
	}
	keys, err := c.rdb.ZRangeByScore(ctx, inferenceHealthDue, &redis.ZRangeBy{Min: "-inf", Max: strconv.FormatInt(now.UnixMilli(), 10), Count: int64(limit)}).Result()
	if err != nil {
		return nil, err
	}
	result := make([]service.InferenceHealthState, 0, len(keys))
	for _, key := range keys {
		raw, err := inferenceHealthClaim.Run(ctx, c.rdb, []string{inferenceHealthDue, key}, lease.Milliseconds(), uuid.NewString()).Result()
		if err != nil {
			return nil, err
		}
		state := parseInferenceHealth(raw)
		if state.AccountID > 0 {
			result = append(result, state)
		}
	}
	return result, nil
}

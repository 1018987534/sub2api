package repository

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

const maxIntelligenceSuccesses = 1024

var _ service.IntelligenceTrafficCache = (*gatewayCache)(nil)
var _ service.IntelligenceRotationCache = (*gatewayCache)(nil)

// One ledger per group, model and protocol, independent of traffic source.
func intelligenceRotationKey(scope service.IntelligenceScope) string {
	scope.Admin = false
	return "rotation:v2:" + intelligenceTrafficKey(scope)
}

func (c *gatewayCache) IntelligenceRotationState(ctx context.Context, scope service.IntelligenceScope) (string, error) {
	raw, err := c.rdb.Get(ctx, intelligenceRotationKey(scope)).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return raw, err
}

// Compare the exact bytes that were read, including the absent-key sentinel.
var advanceIntelligenceRotation = redis.NewScript(`
local current = redis.call('GET', KEYS[1]) or ''
if current ~= ARGV[1] then return redis.error_reply('rotation_conflict') end
redis.call('SET', KEYS[1], ARGV[2], 'EX', ARGV[3])
return 1`)

func (c *gatewayCache) AdvanceIntelligenceRotation(ctx context.Context, scope service.IntelligenceScope, previous, next string) error {
	return advanceIntelligenceRotation.Run(ctx, c.rdb, []string{intelligenceRotationKey(scope)}, previous, next, int64(service.IntelligenceRotationRetention/time.Second)).Err()
}

// Warm the ledger from completed group probes on first use or after eviction.
// This query never touches recovery probes, user requests or the answer body.
func (r *accountRepository) IntelligenceLastChecks(ctx context.Context, scope service.IntelligenceScope, since time.Time) ([]service.IntelligenceLastCheck, error) {
	rows, err := r.sql.QueryContext(ctx, `SELECT account_id,MAX(checked_at) AS last_checked
        FROM intelligence_check_runs WHERE group_id=$1 AND checked_at >= $2 AND account_id>0
        AND config_snapshot->>'model'=$3 AND config_snapshot->>'protocol'=$4
        GROUP BY account_id ORDER BY last_checked,account_id`, scope.GroupID, since, scope.Model, scope.Protocol)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []service.IntelligenceLastCheck
	for rows.Next() {
		var entry service.IntelligenceLastCheck
		if err := rows.Scan(&entry.AccountID, &entry.At); err != nil {
			return nil, err
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}

func intelligenceTrafficKey(scope service.IntelligenceScope) string {
	prefix := "intelligence:traffic:v1:"
	if scope.Admin {
		prefix += "admin:"
	}
	return fmt.Sprintf("%s%d:%s:%x", prefix, scope.GroupID, scope.Protocol, sha256.Sum256([]byte(scope.Model)))
}

func (c *gatewayCache) AddIntelligenceSuccess(ctx context.Context, scope service.IntelligenceScope, event service.IntelligenceSuccess) error {
	raw, err := json.Marshal(event)
	if err != nil {
		return err
	}
	key := intelligenceTrafficKey(scope)
	p := c.rdb.TxPipeline()
	p.LPush(ctx, key, raw)
	p.LTrim(ctx, key, 0, maxIntelligenceSuccesses-1)
	p.Expire(ctx, key, service.IntelligenceTrafficWindow)
	_, err = p.Exec(ctx)
	return err
}

func (c *gatewayCache) RecentIntelligenceSuccesses(ctx context.Context, scope service.IntelligenceScope) ([]service.IntelligenceSuccess, error) {
	raw, err := c.rdb.LRange(ctx, intelligenceTrafficKey(scope), 0, maxIntelligenceSuccesses-1).Result()
	if err != nil {
		return nil, err
	}
	events := make([]service.IntelligenceSuccess, 0, len(raw))
	for _, v := range raw {
		var e service.IntelligenceSuccess
		if json.Unmarshal([]byte(v), &e) == nil {
			events = append(events, e)
		}
	}
	return events, nil
}

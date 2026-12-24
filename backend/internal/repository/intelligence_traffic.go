package repository

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

const maxIntelligenceSuccesses = 1024

var _ service.IntelligenceTrafficCache = (*gatewayCache)(nil)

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

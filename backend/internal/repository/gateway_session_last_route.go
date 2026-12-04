package repository

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

func sessionLastRouteKey(userID int64, session string) string {
	return fmt.Sprintf("session_last_route:v1:%d:%x", userID, sha256.Sum256([]byte(session)))
}

func (c *gatewayCache) GetSessionLastRoute(ctx context.Context, userID int64, session string) (*service.SessionLastRoute, error) {
	if userID <= 0 || strings.TrimSpace(session) == "" {
		return nil, nil
	}
	data, err := c.rdb.Get(ctx, sessionLastRouteKey(userID, session)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var route service.SessionLastRoute
	if err := json.Unmarshal(data, &route); err != nil {
		return nil, err
	}
	return &route, nil
}

var setSessionLastRouteScript = redis.NewScript(`
local previous = redis.call('GET', KEYS[1])
if previous then
  local ok, route = pcall(cjson.decode, previous)
  if ok and type(route) == 'table' and tonumber(route.started_at) and
     tonumber(route.started_at) > tonumber(ARGV[2]) then
    return 0
  end
end
redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[3])
return 1
`)

func (c *gatewayCache) SetSessionLastRoute(ctx context.Context, userID int64, session string, route service.SessionLastRoute, ttl time.Duration) error {
	if userID <= 0 || strings.TrimSpace(session) == "" || route.AccountID <= 0 || route.StartedAt <= 0 || ttl <= 0 {
		return errors.New("invalid session last route")
	}
	data, err := json.Marshal(route)
	if err != nil {
		return err
	}
	return setSessionLastRouteScript.Run(ctx, c.rdb, []string{sessionLastRouteKey(userID, session)}, data, route.StartedAt, ttl.Milliseconds()).Err()
}

var _ service.GatewaySessionLastRouteCache = (*gatewayCache)(nil)

package service

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
)

// SessionLastRoute is independent of group-scoped sticky bindings. Admissions
// are ordered by request start, so a slow old request cannot undo a later switch.
type SessionLastRoute struct {
	GroupID   int64 `json:"group_id"`
	AccountID int64 `json:"account_id"`
	StartedAt int64 `json:"started_at"` // Unix microseconds, exactly representable by Redis Lua.
}

// GatewaySessionLastRouteCache is optional so ordinary cache implementations
// and tests retain their existing behavior. Redis implements both operations.
type GatewaySessionLastRouteCache interface {
	GetSessionLastRoute(context.Context, int64, string) (*SessionLastRoute, error)
	SetSessionLastRoute(context.Context, int64, string, SessionLastRoute, time.Duration) error
}

type groupSwitchSelectionContextKey struct{}

func sessionRouteUserID(ctx context.Context) int64 {
	userID, _ := ctx.Value(ctxkey.UserID).(int64)
	return userID
}

func loadSessionLastRoute(ctx context.Context, cache GatewayCache, session string) *SessionLastRoute {
	store, ok := cache.(GatewaySessionLastRouteCache)
	userID := sessionRouteUserID(ctx)
	if !ok || userID <= 0 || strings.TrimSpace(session) == "" {
		return nil
	}
	route, err := store.GetSessionLastRoute(ctx, userID, session)
	if err != nil || route == nil || route.AccountID <= 0 {
		return nil // A preference must never turn a cache outage into a request failure.
	}
	return route
}

func recordSessionLastRoute(ctx context.Context, cache GatewayCache, groupID *int64, session string, accountID int64) {
	store, ok := cache.(GatewaySessionLastRouteCache)
	userID := sessionRouteUserID(ctx)
	if !ok || userID <= 0 || strings.TrimSpace(session) == "" || accountID <= 0 {
		return
	}
	startedAt, _ := ctx.Value(ctxkey.RequestStart).(time.Time)
	if startedAt.IsZero() {
		startedAt = time.Now()
	}
	// Errors are non-fatal: the account has passed terminal admission.
	_ = store.SetSessionLastRoute(ctx, userID, session, SessionLastRoute{
		GroupID: derefGroupID(groupID), AccountID: accountID, StartedAt: startedAt.UnixMicro(),
	}, stickySessionTTL)
}

func groupSwitchMayReplaceSticky(ctx context.Context, cache GatewayCache, groupID *int64, session string, existingAccountID int64) bool {
	previous := loadSessionLastRoute(ctx, cache, session)
	return previous != nil && previous.GroupID != derefGroupID(groupID) && previous.AccountID == existingAccountID
}

// selectWithGroupSwitchPreference only adds a temporary exclusion. Its fallback
// keeps the caller's hard exclusions, eligibility checks, and original errors.
// It runs before every sticky layer, including a target group's old binding.
func selectWithGroupSwitchPreference(
	ctx context.Context, cache GatewayCache, groupID *int64, session string,
	excludedIDs map[int64]struct{}, canMove bool,
	selectAccount func(context.Context, map[int64]struct{}) (*AccountSelectionResult, error),
) (*AccountSelectionResult, error) {
	excludedIDs = userAccountExclusions(ctx, excludedIDs)
	if applied, _ := ctx.Value(groupSwitchSelectionContextKey{}).(bool); applied {
		return selectAccount(ctx, excludedIDs)
	}
	ctx = context.WithValue(ctx, groupSwitchSelectionContextKey{}, true)
	if !canMove {
		return selectAccount(ctx, excludedIDs)
	}
	previous := loadSessionLastRoute(ctx, cache, session)
	if previous == nil || previous.GroupID == derefGroupID(groupID) {
		return selectAccount(ctx, excludedIDs)
	}
	if _, alreadyExcluded := excludedIDs[previous.AccountID]; alreadyExcluded {
		return selectAccount(ctx, excludedIDs)
	}
	preferredExclusions := cloneExcludedAccountIDs(excludedIDs)
	if preferredExclusions == nil {
		preferredExclusions = make(map[int64]struct{}, 1)
	}
	preferredExclusions[previous.AccountID] = struct{}{}
	selection, err := selectAccount(ctx, preferredExclusions)
	if err == nil && selection != nil && selection.Account != nil {
		markStickyReplaceable(ctx, groupID, session, previous.AccountID)
		slog.Info("group_switch_account_selected", "from_group_id", previous.GroupID,
			"group_id", derefGroupID(groupID), "previous_account_id", previous.AccountID,
			"account_id", selection.Account.ID)
		return selection, nil
	}
	if err != nil && !errors.Is(err, ErrNoAvailableAccounts) && !errors.Is(err, ErrNoAvailableCompactAccounts) {
		return selection, err
	}
	// No alternative satisfies the same constraints. Re-run the normal selector
	// with only the original exclusions; do not relax quota, profit, or group gates.
	slog.Info("group_switch_account_fallback", "from_group_id", previous.GroupID,
		"group_id", derefGroupID(groupID), "previous_account_id", previous.AccountID)
	return selectAccount(ctx, excludedIDs)
}

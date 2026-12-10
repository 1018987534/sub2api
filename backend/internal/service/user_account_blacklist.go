package service

import (
	"context"
	"slices"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
)

// WithUserAccountBlacklist carries authenticated, user-scoped hard exclusions.
// Copy the slice so callers cannot change another request's policy through a cache.
func WithUserAccountBlacklist(ctx context.Context, accountIDs []int64) context.Context {
	return context.WithValue(ctx, ctxkey.UserBlockedAccountIDs, slices.Clone(accountIDs))
}

func userAccountBlocked(ctx context.Context, accountID int64) bool {
	ids, _ := ctx.Value(ctxkey.UserBlockedAccountIDs).([]int64)
	return slices.Contains(ids, accountID)
}

// Never mutate the caller's retry set or the authenticated user's snapshot.
// Blacklisted accounts are hard exclusions, including sticky and fail-open passes.
func userAccountExclusions(ctx context.Context, excluded map[int64]struct{}) map[int64]struct{} {
	ids, _ := ctx.Value(ctxkey.UserBlockedAccountIDs).([]int64)
	if len(ids) == 0 {
		return excluded
	}
	merged := make(map[int64]struct{}, len(excluded)+len(ids))
	for id := range excluded {
		merged[id] = struct{}{}
	}
	for _, id := range ids {
		if id > 0 {
			merged[id] = struct{}{}
		}
	}
	return merged
}

package service

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const maxUserBlockedAccounts = 1000

type UserBlockedAccount struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Platform string `json:"platform"`
}

func (s *adminServiceImpl) loadUserBlockedAccountDetails(ctx context.Context, users ...*User) {
	ids := make(map[int64]struct{})
	for _, user := range users {
		for _, id := range user.BlockedAccountIDs {
			ids[id] = struct{}{}
		}
	}
	if len(ids) == 0 || s.accountRepo == nil {
		return
	}
	requested := make([]int64, 0, len(ids))
	for id := range ids {
		requested = append(requested, id)
	}
	accounts, err := s.accountRepo.GetByIDs(ctx, requested)
	if err != nil {
		slog.Warn("load user blocked account names", "error", err)
		return
	}
	byID := make(map[int64]UserBlockedAccount, len(accounts))
	for _, account := range accounts {
		if account != nil {
			byID[account.ID] = UserBlockedAccount{ID: account.ID, Name: account.Name, Platform: account.Platform}
		}
	}
	for _, user := range users {
		user.BlockedAccounts = make([]UserBlockedAccount, 0, len(user.BlockedAccountIDs))
		for _, id := range user.BlockedAccountIDs {
			if account, ok := byID[id]; ok {
				user.BlockedAccounts = append(user.BlockedAccounts, account)
			}
		}
	}
}

func (s *adminServiceImpl) validateUserBlockedAccounts(ctx context.Context, requested, previous []int64) ([]int64, error) {
	if len(requested) > maxUserBlockedAccounts {
		return nil, infraerrors.BadRequest("USER_ACCOUNT_BLACKLIST_TOO_LARGE", "account blacklist cannot exceed 1000 entries")
	}
	ids := append([]int64{}, requested...)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	newIDs := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			return nil, infraerrors.BadRequest("INVALID_BLOCKED_ACCOUNT_ID", "blocked account IDs must be positive integers")
		}
		// Existing deleted accounts may remain on the list or be removed. Only
		// newly added IDs must resolve, so a stale binding never prevents editing.
		if !slices.Contains(previous, id) {
			newIDs = append(newIDs, id)
		}
	}
	if len(newIDs) == 0 {
		return ids, nil
	}
	accounts, err := s.accountRepo.GetByIDs(ctx, newIDs)
	if err != nil {
		return nil, fmt.Errorf("validate blocked accounts: %w", err)
	}
	found := make(map[int64]bool, len(accounts))
	for _, account := range accounts {
		if account != nil {
			found[account.ID] = true
		}
	}
	for _, id := range newIDs {
		if !found[id] {
			return nil, infraerrors.BadRequest("BLOCKED_ACCOUNT_NOT_FOUND", fmt.Sprintf("account %d does not exist", id))
		}
	}
	return ids, nil
}

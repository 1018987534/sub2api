package service

import (
	"context"
	"errors"
)

// AccountRetryCycle keeps completed failures soft and rotates before reusing an
// account. Policy vetoes and in-flight reservations stay outside this journal.
// A request's caller owns the total attempt budget; selection passes cost none.
type AccountRetryCycle struct {
	Excluded      map[int64]struct{}
	failed        map[int64]struct{}
	lastID        int64
	heldID        int64
	selectionPass uint8
}

func NewAccountRetryCycle(excluded, inherited map[int64]struct{}) *AccountRetryCycle {
	if excluded == nil {
		excluded = make(map[int64]struct{})
	}
	r := &AccountRetryCycle{Excluded: excluded, failed: make(map[int64]struct{})}
	for id := range inherited {
		r.failed[id] = struct{}{}
	}
	return r
}

// RecordFailure is called only after a replay-safe attempt actually failed.
func (r *AccountRetryCycle) RecordFailure(id int64, failures ...*UpstreamFailoverError) {
	if r == nil || id <= 0 {
		return
	}
	if len(failures) > 0 && failures[0] != nil && (failures[0].Stage == GatewayFailureStageAccountAuth || failures[0].Stage == GatewayFailureStageRequestCompatibility) {
		r.RejectAccount(id)
		return
	}
	// The previous round's last account was held only to avoid repeating it
	// immediately. Once another account failed, it is eligible in this round.
	if r.selectionPass == 1 && r.heldID != 0 && r.heldID != id {
		delete(r.Excluded, r.heldID)
		delete(r.failed, r.heldID)
	}
	r.selectionPass, r.heldID = 0, 0
	r.lastID = id
	r.failed[id] = struct{}{}
	r.Excluded[id] = struct{}{}
}

// RejectAccount makes a non-retryable admission/policy veto survive new rounds.
func (r *AccountRetryCycle) RejectAccount(id int64) {
	if r == nil {
		return
	}
	delete(r.failed, id)
	if r.heldID == id {
		r.heldID = 0
	}
	r.Excluded[id] = struct{}{}
}

// RetrySelection restarts a completed round, still holding its last account.
// Only if no other eligible account exists is that last account released too.
// This gives ABABAB for two accounts and AAAAAA for one, without hiding real
// selector failures, relaxing eligibility, or spinning on an unavailable pool.
func (r *AccountRetryCycle) RetrySelection(ctx context.Context, selected *AccountSelectionResult, err error) bool {
	if r == nil || selected != nil || (ctx != nil && ctx.Err() != nil) {
		return false
	}
	if err != nil && !errors.Is(err, ErrNoAvailableAccounts) && !errors.Is(err, ErrNoAvailableCompactAccounts) {
		return false
	}
	if r.selectionPass == 0 {
		if len(r.failed) == 0 {
			return false
		}
		hold := int64(0)
		for id := range r.failed {
			if id == r.lastID {
				hold = id
				continue
			}
			delete(r.Excluded, id)
			delete(r.failed, id)
		}
		r.selectionPass, r.heldID = 1, hold
		return true
	}
	if r.selectionPass == 1 && r.heldID != 0 {
		delete(r.Excluded, r.heldID)
		delete(r.failed, r.heldID)
		r.heldID, r.selectionPass = 0, 2
		return true
	}
	return false
}

// Inference traffic opts in at both API-key authentication middlewares. Fixed
// administrator diagnostics retain their explicit, account-bound contract.
type accountRotationContextKey struct{}

func WithAccountRotation(ctx context.Context) context.Context {
	return context.WithValue(ctx, accountRotationContextKey{}, true)
}
func AccountRotationPreferred(ctx context.Context) bool {
	return ctx != nil && ctx.Value(accountRotationContextKey{}) == true
}

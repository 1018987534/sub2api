package service

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// A selection is not a successful forward. Only request handlers which have a
// terminal success hook opt in. Standalone selectors keep their old contract.
// This state outlives a retry round, but never a request. In particular it does
// not inherit the retry journal's exclusions, vetoes or in-flight accounts.
type stickySuccessKey struct{}
type stickyScope struct {
	group int64
	key   string
}
type stickyObservation struct {
	initial     int64
	selected    int64
	replaceable bool
}
type stickySuccessState struct {
	mu     sync.Mutex
	routes map[stickyScope]stickyObservation
}

// WithStickySuccessOnly installs a request-local journal, not a shared binding.
func WithStickySuccessOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, stickySuccessKey{}, &stickySuccessState{routes: make(map[stickyScope]stickyObservation)})
}

func stickyState(ctx context.Context) *stickySuccessState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(stickySuccessKey{}).(*stickySuccessState)
	return state
}

func observeSticky(ctx context.Context, groupID *int64, key string, id int64) {
	state := stickyState(ctx)
	if state == nil || key == "" {
		return
	}
	scope := stickyScope{derefGroupID(groupID), key}
	state.mu.Lock()
	defer state.mu.Unlock()
	if _, seen := state.routes[scope]; !seen {
		state.routes[scope] = stickyObservation{initial: id}
	}
}

// noteStickyCandidate ties a subsequent real failure to the latest ordinary
// selection, never to the full exclusion set. A protected selection supplies 0.
func noteStickyCandidate(ctx context.Context, groupID *int64, key string, selected int64) int64 {
	state := stickyState(ctx)
	if state == nil || key == "" {
		return 0
	}
	scope := stickyScope{derefGroupID(groupID), key}
	state.mu.Lock()
	defer state.mu.Unlock()
	entry, seen := state.routes[scope]
	if !seen || entry.initial <= 0 {
		return 0
	}
	entry.selected = selected
	state.routes[scope] = entry
	return entry.initial
}

// Only the account observed at the start of this request can be displaced.
// Never widen the CAS to every ID the scheduler happened to exclude.
func markStickyReplaceable(ctx context.Context, groupID *int64, key string, id int64) {
	state := stickyState(ctx)
	if state == nil || id <= 0 {
		return
	}
	scope := stickyScope{derefGroupID(groupID), key}
	state.mu.Lock()
	defer state.mu.Unlock()
	entry := state.routes[scope]
	if entry.initial != id {
		return
	}
	entry.replaceable = true
	state.routes[scope] = entry
}

// RecordStickyFailover is only called on a replay-safe forward failure, never
// for a price, permission, transport-compatibility or concurrency rejection.
func (s *OpenAIGatewayService) RecordStickyFailover(ctx context.Context, groupID *int64, hash string, id int64, failure *UpstreamFailoverError) {
	recordStickyFailover(ctx, groupID, s.openAISessionCacheKey(hash), id, failure)
}

func (s *GatewayService) RecordStickyFailover(ctx context.Context, groupID *int64, hash string, id int64, failure *UpstreamFailoverError) {
	recordStickyFailover(ctx, groupID, "gateway:"+hash, id, failure)
}

func recordStickyFailover(ctx context.Context, groupID *int64, key string, id int64, failure *UpstreamFailoverError) {
	// An actual upstream rejection permits rebinding this conversation on
	// success, even though it has no impact on global account health. Local
	// capability checks and admission vetoes still cannot displace a binding.
	if !failure.ShouldRetryNextAccount() || (!failure.ShouldReportAccountScheduleFailure() && !failure.IsInferenceRejection()) {
		return
	}
	state := stickyState(ctx)
	if state == nil || id <= 0 {
		return
	}
	scope := stickyScope{derefGroupID(groupID), key}
	state.mu.Lock()
	defer state.mu.Unlock()
	entry := state.routes[scope]
	if entry.initial > 0 && (id == entry.initial || id == entry.selected) {
		// A real forward failure can authorize replacing the original route even
		// when the scheduler had already escaped that owner before trying id.
		entry.replaceable = true
		state.routes[scope] = entry
	}
}

func compareSticky(ctx context.Context, cache GatewayCache, group int64, key string, id int64, replace []int64, ttl time.Duration) (bool, error) {
	if cas, ok := cache.(GatewayStickySessionCompareCache); ok {
		return cas.CompareAndBindSessionAccountID(ctx, group, key, id, replace, ttl)
	}
	// Redis has atomic CAS. Non-CAS adapters must at least preserve a known
	// different binding instead of unconditionally clobbering it on fallback.
	old, err := cache.GetSessionAccountID(ctx, group, key)
	if err != nil && !errors.Is(err, ErrStickySessionNotFound) {
		return false, err
	}
	if old > 0 && old != id && !slices.Contains(replace, old) {
		return false, nil
	}
	err = cache.SetSessionAccountID(ctx, group, key, id, ttl)
	return err == nil, err
}

func commitServedSticky(ctx context.Context, cache GatewayCache, groupID *int64, key, route string, id int64, replace []int64, ttl time.Duration) (bool, []int64, error) {
	state := stickyState(ctx)
	scope := stickyScope{derefGroupID(groupID), route}
	if state != nil {
		state.mu.Lock()
		entry := state.routes[scope]
		state.mu.Unlock()
		if entry.initial > 0 && entry.initial != id && !slices.Contains(replace, entry.initial) {
			if !entry.replaceable {
				// Temporary spillover: leave even a legacy-only binding untouched.
				recordSessionLastRoute(ctx, cache, groupID, route, id)
				return false, nil, nil
			}
			replace = append(replace, entry.initial)
		}
	}
	written, err := compareSticky(ctx, cache, scope.group, key, id, replace, ttl)
	if written && err == nil && state != nil {
		// A WS connection can serve multiple turns. The next one must not reuse
		// the previous turn's permission to displace an account.
		state.mu.Lock()
		state.routes[scope] = stickyObservation{initial: id}
		state.mu.Unlock()
		recordSessionLastRoute(ctx, cache, groupID, route, id)
	}
	return written, replace, err
}

// CommitOpenAISticky runs after a complete forward (or a successful WS turn).
// Legacy compatibility is subordinate to the primary CAS: on a lost race we
// must not resurrect the older value through a legacy write.
func (s *OpenAIGatewayService) CommitOpenAISticky(ctx context.Context, groupID *int64, hash string, id int64) error {
	if s == nil || s.cache == nil || id <= 0 || hash == "" || preserveOpenAIGuardianParentBinding(ctx, hash) {
		return nil
	}
	key := s.openAISessionCacheKey(hash)
	if key == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	ttl := s.openAIWSSessionStickyTTL()
	ok, replace, err := commitServedSticky(ctx, s.cache, groupID, key, key, id, nil, ttl)
	if err != nil || !ok || !s.openAISessionHashDualWriteOldEnabled() {
		return err
	}
	legacy := s.openAILegacySessionCacheKey(ctx, hash)
	if legacy == "" {
		return nil
	}
	ok, err = compareSticky(ctx, s.cache, derefGroupID(groupID), legacy, id, replace, s.openAIStickyLegacyTTL(ttl))
	if ok && err == nil {
		openAIStickyLegacyDualWriteTotal.Add(1)
	}
	return err
}

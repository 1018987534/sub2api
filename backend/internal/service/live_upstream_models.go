package service

import (
	"context"
	"time"

	"golang.org/x/sync/errgroup"
)

const liveModelListingTimeout = 5 * time.Second

func (s *BatchImagePublicService) SetAccountModelSyncService(syncer *AccountModelSyncService) {
	if s != nil {
		s.accountModelSync = syncer
	}
}

func (s *GatewayService) SetAccountModelSyncService(syncer *AccountModelSyncService) {
	if s != nil {
		s.accountModelSync = syncer
	}
}

func (s *GeminiMessagesCompatService) SetAccountModelSyncService(syncer *AccountModelSyncService) {
	if s != nil {
		s.accountModelSync = syncer
	}
}

func (s *OpenAIGatewayService) SetAccountModelSyncService(syncer *AccountModelSyncService) {
	if s != nil {
		s.accountModelSync = syncer
	}
}

// Every listing rechecks the eligible saved accounts, regardless of the previous
// refresh time. Only overlapping requests are coalesced by Sync. Persistence uses
// its existing optimistic identity check and scheduler-outbox transaction, so
// newly advertised models are also routable, not just displayed.
// Failure keeps the last successful mapping and never changes account health.
func (s *AccountModelSyncService) refreshForListing(ctx context.Context, accounts []Account) bool {
	if s == nil {
		return false
	}
	ids := make(map[int64]struct{})
	for i := range accounts {
		if AutomaticModelSyncEnabled(&accounts[i]) {
			ids[accounts[i].ID] = struct{}{}
		}
	}
	if len(ids) == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, liveModelListingTimeout)
	defer cancel()
	var workers errgroup.Group
	workers.SetLimit(4)
	for id := range ids {
		workers.Go(func() error {
			if ctx.Err() == nil {
				_, _ = s.Sync(ctx, id, true)
			}
			return nil
		})
	}
	_ = workers.Wait()
	return true
}

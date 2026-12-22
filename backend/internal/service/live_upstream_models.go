package service

import (
	"context"
	"sort"
)

// The administrator picker and client listings use the same last successful
// directory as the scheduler. Only the poller and Sync now perform discovery.
func (s *AccountModelSyncService) ListAccountModelIDs(_ context.Context, account *Account) ([]string, error) {
	if !AutomaticModelSyncEnabled(account) {
		return nil, ErrModelSyncChanged
	}
	mapping := scheduledListingMapping(account)
	ids := make([]string, 0, len(mapping))
	for id := range mapping {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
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

// A managed empty directory is authoritative; it must not trigger defaults
// or reuse a group list cached before an account opted in.
func hasScheduledModelAccount(accounts []Account) bool {
	for i := range accounts {
		if AutomaticModelSyncEnabled(&accounts[i]) {
			return true
		}
	}
	return false
}

func modelListingMapping(account *Account) map[string]string {
	if AutomaticModelSyncEnabled(account) {
		return scheduledListingMapping(account)
	}
	return account.GetModelMapping()
}

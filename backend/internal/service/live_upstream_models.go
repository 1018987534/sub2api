package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"sort"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"golang.org/x/sync/errgroup"
)

const liveModelListingTimeout = 5 * time.Second

// ListAccountModelIDs serves the test picker from the same live discovery used by
// client catalogs. It never persists the result or falls back to a platform list.
func (s *AccountModelSyncService) ListAccountModelIDs(ctx context.Context, account *Account) ([]string, error) {
	if ScheduledOpenAIModelSyncEnabled(account) {
		mapping := scheduledOpenAIListingMapping(account)
		ids := make([]string, 0, len(mapping))
		for id := range mapping {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		return ids, nil
	}
	if s == nil || s.fetch == nil {
		return nil, infraerrors.ServiceUnavailable("UPSTREAM_MODEL_SYNC_UNAVAILABLE", "模型查询服务不可用")
	}
	if !AutomaticModelSyncEnabled(account) {
		return nil, ErrModelSyncChanged
	}
	ctx, cancel := context.WithTimeout(ctx, liveModelListingTimeout)
	defer cancel()
	models, err := s.discoverForListing(ctx, account)
	if err != nil {
		return nil, infraerrors.New(502, "UPSTREAM_MODEL_LIST_FAILED", "获取上游模型列表失败，请重试或检查上游配置")
	}
	mapping, _, _ := followedModelMapping(account, models)
	ids := make([]string, 0, len(mapping))
	for id := range mapping {
		if id = strings.TrimSpace(id); id != "" && !strings.ContainsAny(id, "*?") {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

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

// Directory entries are request-local display data, never account configuration.
// A failed discovery must not resurrect an old whitelist or constrain dispatch.
// Explicit aliases are configuration and remain independent of this directory.
func (s *AccountModelSyncService) refreshForListing(ctx context.Context, accounts []Account) ([]Account, bool) {
	if s == nil || s.fetch == nil {
		return accounts, false
	}
	views := append([]Account(nil), accounts...)
	live := false
	ctx, cancel := context.WithTimeout(ctx, liveModelListingTimeout)
	defer cancel()
	var workers errgroup.Group
	workers.SetLimit(4)
	for i := range accounts {
		if !AutomaticModelSyncEnabled(&accounts[i]) {
			continue
		}
		live = true
		if ScheduledOpenAIModelSyncEnabled(&accounts[i]) {
			continue
		}
		i := i
		views[i].Credentials = maps.Clone(accounts[i].Credentials)
		if views[i].Credentials == nil {
			views[i].Credentials = make(map[string]any)
		}
		views[i].Credentials["model_mapping"] = automaticModelAliases(&accounts[i])
		workers.Go(func() error {
			models, err := s.discoverForListing(ctx, &accounts[i])
			if err == nil {
				mapping, _, _ := followedModelMapping(&accounts[i], models)
				views[i].Credentials["model_mapping"] = mapping
			}
			return nil
		})
	}
	_ = workers.Wait()
	return views, live
}

func (s *AccountModelSyncService) discoverForListing(ctx context.Context, account *Account) ([]string, error) {
	// Include the saved route identity: a key rotation or concurrent route edit
	// must not coalesce with a request using different upstream credentials.
	identity, _ := json.Marshal([]any{account.ID, account.Platform, account.Credentials, account.ProxyID})
	key := fmt.Sprintf("listing:%x", sha256.Sum256(identity))
	result := s.flights.DoChan(key, func() (any, error) {
		if s.fetchSlots != nil {
			select {
			case s.fetchSlots <- struct{}{}:
				defer func() { <-s.fetchSlots }()
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		models, _, err := s.fetch(ctx, account)
		if err != nil {
			return nil, err
		}
		valid := make([]string, 0, len(models))
		for _, model := range models {
			model = strings.TrimSpace(model)
			if model != "" && !strings.ContainsAny(model, "*?") {
				valid = append(valid, model)
			}
		}
		return valid, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case value := <-result:
		if value.Err != nil {
			return nil, value.Err
		}
		return value.Val.([]string), nil
	}
}

func modelListingMapping(account *Account) map[string]string {
	if ScheduledOpenAIModelSyncEnabled(account) {
		return scheduledOpenAIListingMapping(account)
	}
	if AutomaticModelSyncEnabled(account) {
		return stringMappingFromRaw(account.Credentials["model_mapping"])
	}
	return account.GetModelMapping()
}

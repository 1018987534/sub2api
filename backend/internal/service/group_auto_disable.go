package service

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/releasecontrol"
)

const GroupAutoDisableFailureThreshold = 3
const groupAutoDisablePollInterval = 10 * time.Second

// GroupAutoDisableRepository only changes active -> inactive. Recovery of an
// account never re-enables a group; that is always an administrator action.
type GroupAutoDisableRepository interface {
	AutoDisableEmptyGroups(context.Context, int64) ([]int64, error)
}

// GroupHasUsableAccount applies the request-independent account admission rules.
// It does not probe upstreams, interpret per-model failures as an empty group, or
// mistake temporary concurrency saturation for an unusable account.
func GroupHasUsableAccount(group *Group, accounts []Account) bool {
	if group == nil || group.Platform == PlatformComposite {
		return false
	}
	for i := range accounts {
		account := &accounts[i]
		if !account.IsSchedulable() {
			continue
		}
		if account.Platform != group.Platform && !((group.Platform == PlatformAnthropic || group.Platform == PlatformGemini) && account.IsMixedSchedulingEnabled()) {
			continue
		}
		if group.RequireOAuthOnly && groupSupportsOAuthOnlyFilter(group.Platform) && account.Type == AccountTypeAPIKey {
			continue
		}
		if group.RequirePrivacySet && groupSupportsOAuthOnlyFilter(group.Platform) && !account.IsPrivacySet() {
			continue
		}
		return true
	}
	return false
}

func applyGroupAutoDisableChanges(ctx context.Context, ids []int64, invalidator APIKeyAuthCacheInvalidator) {
	for _, id := range ids {
		if invalidator != nil {
			invalidator.InvalidateAuthCacheByGroupID(ctx, id)
		}
		slog.Info("group_auto_disabled", "group_id", id, "reason", "no_schedulable_accounts")
	}
}

func syncGroupAutoDisable(ctx context.Context, repo GroupRepository, invalidator APIKeyAuthCacheInvalidator, group *Group) error {
	if group == nil || !group.AutoDisableEnabled || !group.IsActive() {
		return nil
	}
	writer, ok := repo.(GroupAutoDisableRepository)
	if !ok {
		return fmt.Errorf("group auto disable repository is unavailable")
	}
	ids, err := writer.AutoDisableEmptyGroups(ctx, group.ID)
	if err != nil {
		return err
	}
	applyGroupAutoDisableChanges(ctx, ids, invalidator)
	current, err := repo.GetByIDLite(ctx, group.ID)
	if err != nil {
		return err
	}
	group.Status, group.UpdatedAt = current.Status, current.UpdatedAt
	return nil
}

// Per-group two-hour schedules and rapid confirmations persist across restarts.
// Only the active control owner runs this worker, never a passive candidate.
type GroupAutoDisableService struct {
	repo             GroupAutoDisableRepository
	invalidator      APIKeyAuthCacheInvalidator
	ctx              context.Context
	cancel           context.CancelFunc
	mu               sync.Mutex
	wg               sync.WaitGroup
	started, stopped bool
}

func NewGroupAutoDisableService(repo GroupAutoDisableRepository, invalidator APIKeyAuthCacheInvalidator) *GroupAutoDisableService {
	ctx, cancel := context.WithCancel(context.Background())
	return &GroupAutoDisableService{repo: repo, invalidator: invalidator, ctx: ctx, cancel: cancel}
}

func ProvideGroupAutoDisableService(repo GroupRepository, invalidator APIKeyAuthCacheInvalidator, cfg *config.Config) *GroupAutoDisableService {
	writer, _ := repo.(GroupAutoDisableRepository)
	svc := NewGroupAutoDisableService(writer, invalidator)
	if controlPlaneEnabled(cfg) {
		releasecontrol.Start("GroupAutoDisable", svc.Start)
	}
	return svc
}

func (s *GroupAutoDisableService) RunOnce(ctx context.Context) error {
	if s == nil || s.repo == nil {
		return nil
	}
	ids, err := s.repo.AutoDisableEmptyGroups(ctx, 0)
	if err != nil {
		return err
	}
	applyGroupAutoDisableChanges(ctx, ids, s.invalidator)
	return nil
}

func (s *GroupAutoDisableService) Start() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.stopped {
		return
	}
	s.started = true
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(groupAutoDisablePollInterval)
		defer ticker.Stop()
		for {
			ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
			if err := s.RunOnce(ctx); err != nil && s.ctx.Err() == nil {
				slog.Warn("group_auto_disable_check_failed", "error", err)
			}
			cancel()
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (s *GroupAutoDisableService) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.stopped = true
	s.cancel()
	s.mu.Unlock()
	s.wg.Wait()
}

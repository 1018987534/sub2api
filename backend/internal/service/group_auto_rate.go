package service

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/releasecontrol"
)

// GroupAutoRateChange records only committed price changes, never credentials.
type GroupAutoRateChange struct {
	GroupID        int64
	PreviousRate   float64
	RateMultiplier float64
	MaxAccountRate float64
}

// GroupAutoRateRepository is separate from the gateway group repository contract.
// groupID=0 reconciles every enabled group; a positive ID reconciles one group.
// Pricing and both durable cache outboxes must commit together.
type GroupAutoRateRepository interface {
	SyncAutoRates(ctx context.Context, groupID int64) ([]GroupAutoRateChange, error)
}

func normalizeGroupProfitConfig(platform string, filter, auto bool, margin, buffer float64) (bool, bool, float64, float64) {
	filter = filter && profitControlPlatformSupported(platform)
	auto = auto && autoRatePlatformSupported(platform)
	if !auto {
		_, margin, buffer = NormalizeProfitControlConfig(platform, filter, margin, buffer)
	} else {
		margin, buffer = persistedGroupProfitRatio(margin), persistedGroupProfitRatio(buffer)
	}
	return filter, auto, margin, buffer
}

// Match NUMERIC(10,4) storage before validating the divisor. A direct API value
// such as 0.99999 must not be accepted and then silently stored as 1.0000.
func persistedGroupProfitRatio(value float64) float64 {
	if validProfitControlRatio(value) {
		return math.Round(value*10000) / 10000
	}
	return value
}

func autoRatePlatformSupported(platform string) bool {
	return platform != "" && platform != PlatformComposite
}

// ValidateGroupProfitConfig keeps automatic pricing independent of whether a
// platform has the scheduling profit gate. Composite groups route other groups
// and do not have their own account cost pool.
func ValidateGroupProfitConfig(platform string, filter, auto bool, margin, buffer float64) error {
	if err := ValidateProfitControlConfig(platform, filter, margin, buffer); err != nil {
		return err
	}
	if auto {
		if !autoRatePlatformSupported(platform) {
			return fmt.Errorf("倍率自动调整仅支持直接绑定账号的分组")
		}
		return ValidateProfitControlConfig(PlatformOpenAI, true, persistedGroupProfitRatio(margin), persistedGroupProfitRatio(buffer))
	}
	return nil
}

// syncGroupAutoRate is also used after admin saves, including account copying.
func syncGroupAutoRate(ctx context.Context, repo GroupRepository, invalidator APIKeyAuthCacheInvalidator, group *Group) error {
	if group == nil || !group.AutoRateEnabled {
		return nil
	}
	writer, ok := repo.(GroupAutoRateRepository)
	if !ok {
		return fmt.Errorf("group auto rate repository is unavailable")
	}
	changes, err := writer.SyncAutoRates(ctx, group.ID)
	if err != nil {
		return err
	}
	applyGroupAutoRateChanges(ctx, changes, invalidator)
	// A concurrent reconciler may have updated the price before this call.
	current, err := repo.GetByIDLite(ctx, group.ID)
	if err != nil {
		return err
	}
	group.RateMultiplier = current.RateMultiplier
	group.UpdatedAt = current.UpdatedAt
	return nil
}

func applyGroupAutoRateChanges(ctx context.Context, changes []GroupAutoRateChange, invalidator APIKeyAuthCacheInvalidator) {
	for _, change := range changes {
		if invalidator != nil {
			invalidator.InvalidateAuthCacheByGroupID(ctx, change.GroupID)
		}
		slog.Info("group_auto_rate_updated", "group_id", change.GroupID,
			"old_rate_multiplier", change.PreviousRate, "new_rate_multiplier", change.RateMultiplier,
			"max_account_rate", change.MaxAccountRate)
	}
}

// GroupAutoRateService also catches manual costs, membership changes and deletes.
// It runs independently of upstream probing, including when probing is disabled.
type GroupAutoRateService struct {
	repo        GroupAutoRateRepository
	invalidator APIKeyAuthCacheInvalidator
	ctx         context.Context
	cancel      context.CancelFunc
	mu          sync.Mutex
	wg          sync.WaitGroup
	started     bool
	stopped     bool
}

func NewGroupAutoRateService(repo GroupAutoRateRepository, invalidator APIKeyAuthCacheInvalidator) *GroupAutoRateService {
	ctx, cancel := context.WithCancel(context.Background())
	return &GroupAutoRateService{repo: repo, invalidator: invalidator, ctx: ctx, cancel: cancel}
}

func ProvideGroupAutoRateService(repo GroupRepository, invalidator APIKeyAuthCacheInvalidator, cfg *config.Config) *GroupAutoRateService {
	writer, _ := repo.(GroupAutoRateRepository)
	svc := NewGroupAutoRateService(writer, invalidator)
	if controlPlaneEnabled(cfg) {
		releasecontrol.Start("GroupAutoRate", svc.Start)
	}
	return svc
}

func (s *GroupAutoRateService) RunOnce(ctx context.Context) error {
	if s == nil || s.repo == nil {
		return nil
	}
	changes, err := s.repo.SyncAutoRates(ctx, 0)
	if err != nil {
		return err
	}
	applyGroupAutoRateChanges(ctx, changes, s.invalidator)
	return nil
}

func (s *GroupAutoRateService) Start() {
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
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
			if err := s.RunOnce(ctx); err != nil && s.ctx.Err() == nil {
				slog.Warn("group_auto_rate_sync_failed", "error", err)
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

func (s *GroupAutoRateService) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.stopped = true
	s.cancel()
	s.mu.Unlock()
	s.wg.Wait()
}

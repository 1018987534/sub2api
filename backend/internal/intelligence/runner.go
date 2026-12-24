package intelligence

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// Runner has its own bounded pool, database leases and lifecycle. Actual
// IntervalMinutes is authoritative; public display copy never controls requests.
type Runner struct {
	Store   Store
	Probe   Prober
	Enabled func(context.Context) bool
	ctx     context.Context
	cancel  context.CancelFunc
	slots   chan struct{}
	mu      sync.Mutex
	closed  bool
	started bool
	wg      sync.WaitGroup
	now     func() time.Time

	refreshReference func(context.Context) error

	// Only the scheduling goroutine accesses these fields. Manual runs keep
	// their immediate path and share only the existing bounded worker pool.
	nextRefresh      time.Time
	lastScheduled    time.Time
	launchInterval   time.Duration
	legacyReconciled bool
}

func NewRunner(store Store, probe Prober, enabled func(context.Context) bool) *Runner {
	ctx, cancel := context.WithCancel(context.Background())
	return &Runner{
		Store: store, Probe: probe, Enabled: enabled, ctx: ctx, cancel: cancel,
		slots: make(chan struct{}, 4), now: time.Now, refreshReference: liveDubias.refresh,
	}
}
func (r *Runner) Start() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started || r.closed {
		return
	}
	r.started = true
	// Only the control runner owns updates. Stop cancels in-flight downloads;
	// never block the scheduling loop or consume a model probe slot.
	r.wg.Go(func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		runDubiasUpdates(r.ctx, ticker.C, r.refreshReference)
	})
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		prune := time.NewTicker(time.Hour)
		defer prune.Stop()
		for {
			select {
			case <-r.ctx.Done():
				return
			case <-tick.C:
				ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
				if err := r.tick(ctx); err != nil && !errors.Is(err, ErrConflict) && ctx.Err() == nil {
					slog.Warn("intelligence check scheduling failed", "error", err)
				}
				cancel()
			case <-prune.C:
				ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
				if err := r.Store.Prune(ctx); err != nil && ctx.Err() == nil {
					slog.Warn("intelligence history cleanup failed", "error", err)
				}
				cancel()
			}
		}
	}()
}

func (r *Runner) tick(ctx context.Context) error {
	now := r.now()
	if !now.Before(r.nextRefresh) {
		r.nextRefresh = now.Add(10 * time.Second)
		r.launchInterval = 0 // A failed refresh must not keep launching stale settings.
		if err := r.reconcileGroupEligibility(ctx); err != nil {
			return err
		}
		if r.Enabled == nil || r.Enabled(ctx) {
			r.legacyReconciled = r.reconcileProtection(r.ctx, r.legacyReconciled)
			configs, err := r.Store.Configs(ctx)
			if err != nil {
				return err
			}
			r.launchInterval = scheduledLaunchInterval(configs)
		}
	}
	now = r.now()
	if r.launchInterval == 0 || (!r.lastScheduled.IsZero() && now.Sub(r.lastScheduled) < r.launchInterval) {
		return nil
	}
	if err := r.launch(ctx, ProbeKey{}, false); err != nil {
		return err
	}
	r.lastScheduled = r.now()
	return nil
}

// Pace starts across the configured workload rather than filling all four
// workers at once. Leave 20% spare scheduling capacity for mixed intervals and
// busy workers; the persisted due times still enforce each probe's interval.
func scheduledLaunchInterval(configs []Config) time.Duration {
	var perMinute float64
	for _, c := range configs {
		if c.Enabled && c.IntervalMinutes > 0 {
			perMinute += 1 / float64(c.IntervalMinutes)
		}
	}
	if perMinute == 0 {
		return 0
	}
	return max(time.Second, min(time.Minute, time.Duration(float64(time.Minute)*0.8/perMinute)))
}

func (r *Runner) reconcileGroupEligibility(ctx context.Context) error {
	if reconciler, ok := r.Store.(interface{ ReconcileGroupEligibility(context.Context) error }); ok {
		return reconciler.ReconcileGroupEligibility(ctx)
	}
	return nil
}

func (r *Runner) reconcileProtection(ctx context.Context, legacyReconciled bool) bool {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if !legacyReconciled {
		if reconciler, ok := r.Store.(interface{ ReconcileLegacyProtection(context.Context) error }); ok {
			if err := reconciler.ReconcileLegacyProtection(ctx); err != nil {
				slog.Warn("intelligence legacy pause reconciliation failed", "error", err)
				return false
			}
		}
	}
	if reconciler, ok := r.Store.(interface{ ReconcileProtectionScopes(context.Context) error }); ok {
		if err := reconciler.ReconcileProtectionScopes(ctx); err != nil {
			slog.Warn("intelligence protection scope reconciliation failed", "error", err)
		}
	}
	return true
}

func (r *Runner) RunNow(ctx context.Context, key ProbeKey) error {
	if key.GroupID <= 0 || key.ProbeID < 0 {
		return ErrInvalid
	}
	if err := r.reconcileGroupEligibility(ctx); err != nil {
		return err
	}
	if r.Enabled != nil && !r.Enabled(ctx) {
		return errors.New("V2 intelligence checks are disabled")
	}
	return r.launch(ctx, key, true)
}
func (r *Runner) launch(ctx context.Context, key ProbeKey, manual bool) error {
	// Serialize Stop/Add to avoid WaitGroup.Add racing with shutdown.
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return context.Canceled
	}
	select {
	case r.slots <- struct{}{}:
	default:
		return ErrConflict
	}
	claimCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	claim, err := r.Store.Claim(claimCtx, key, manual)
	if err != nil {
		<-r.slots
		return err
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer func() { <-r.slots }()
		record := r.Probe.Run(r.ctx, claim.Config)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := r.Store.Finish(ctx, claim, record); err != nil {
			slog.Error("intelligence result persistence failed", "group_id", claim.Config.GroupID, "probe_id", claim.Config.ProbeID, "error", err)
		}
	}()
	return nil
}
func (r *Runner) Stop() { r.mu.Lock(); r.closed = true; r.cancel(); r.mu.Unlock(); r.wg.Wait() }

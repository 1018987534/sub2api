package service

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"go.uber.org/zap"
)

// ChannelMonitorV2Stability summarizes the same account attempts as the home
// dashboard. It is a current 6/24h account window, not the passive chart range.
// No account identities or absolute fleet request counts are exposed publicly.
type ChannelMonitorV2Stability struct {
	Rate         *float64 `json:"rate"`
	HasSamples   bool     `json:"has_samples"`
	Reliable     bool     `json:"reliable"`
	WindowHours  int      `json:"window_hours"`
	MixedWindows bool     `json:"mixed_windows"`
}

func (s *ChannelMonitorV2Service) SetAccountMetricsReader(reader func(context.Context) ([]AccountFirstTokenLatencyMetric, error)) {
	s.accountMetrics = reader
}

func (s *ChannelMonitorV2Service) enrichGroupStability(ctx context.Context, matrix *ChannelMonitorV2Matrix) {
	if matrix == nil || matrix.GroupBy != ChannelMonitorV2GroupByPlatformGroup || s.accountMetrics == nil {
		return
	}
	visible := make(map[int64]struct{})
	for i := range matrix.Items {
		row := &matrix.Items[i]
		if row.Platform == PlatformOpenAI && row.GroupID != nil {
			visible[*row.GroupID] = struct{}{}
			row.Stability = nil
		}
	}
	if len(visible) == 0 {
		return
	}
	metrics, err := s.accountMetrics(ctx)
	if err != nil {
		// Optional statistics must not take down the existing passive monitor.
		logger.L().Warn("channel_monitor.account_stability_read_failed", zap.Error(err))
		return
	}
	type aggregate struct {
		stats   AccountStabilityStats
		windows map[int]bool
		seen    map[int64]bool
	}
	groups := make(map[int64]*aggregate, len(visible))
	for _, metric := range metrics {
		for _, group := range metric.Groups {
			if _, ok := visible[group.GroupID]; !ok {
				continue
			}
			a := groups[group.GroupID]
			if a == nil {
				a = &aggregate{windows: make(map[int]bool), seen: make(map[int64]bool)}
				groups[group.GroupID] = a
			}
			if a.seen[metric.AccountID] {
				continue
			}
			a.seen[metric.AccountID] = true
			a.stats.SuccessCount += metric.StabilitySuccessCount
			a.stats.FailureCount += metric.StabilityFailureCount
			// Excluded attempts never enter the rate or reliability denominator.
			if metric.StabilitySuccessCount+metric.StabilityFailureCount > 0 {
				hours := metric.StabilityWindowHours
				if hours != 6 && hours != 24 {
					hours = 24
				}
				a.windows[hours] = true
				if hours > a.stats.WindowHours {
					a.stats.WindowHours = hours
				}
			}
		}
	}
	for i := range matrix.Items {
		row := &matrix.Items[i]
		if row.Platform != PlatformOpenAI || row.GroupID == nil {
			continue
		}
		a := groups[*row.GroupID]
		if a == nil {
			continue
		}
		rate := a.stats.Rate()
		row.Stability = &ChannelMonitorV2Stability{
			Rate: rate, HasSamples: rate != nil, Reliable: a.stats.Reliable(),
			WindowHours: a.stats.WindowHours, MixedWindows: len(a.windows) > 1,
		}
	}
}

//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestChannelTimePricingExcludedDates(t *testing.T) {
	config := &ChannelTimePricing{Timezone: "Asia/Shanghai", WeekdaysOnly: true, ExcludedDates: []string{"10-01", "2026-12-16"}, Periods: onePeriod()}
	require.NoError(t, validateChannelTimePricing(config))
	for _, tc := range []struct {
		at   string
		want float64
	}{
		{"2026-12-15T02:00:00Z", 2},
		{"2026-12-19T02:00:00Z", 1},
		{"2026-10-01T02:00:00Z", 1},
		{"2027-10-01T02:00:00Z", 1},
		{"2026-12-16T02:00:00Z", 1},
		{"2027-12-16T02:00:00Z", 2},
		{"2026-12-15T04:00:00Z", 1},
	} {
		t.Run(tc.at, func(t *testing.T) {
			at, err := time.Parse(time.RFC3339, tc.at)
			require.NoError(t, err)
			require.Equal(t, tc.want, config.MultiplierAt(at))
		})
	}
	// Match the pricing timezone, not the UTC calendar day.
	config.WeekdaysOnly = false
	config.Periods = []ChannelTimePricingPeriod{{StartTime: "00:00", EndTime: "02:00", Multiplier: 2}}
	at, err := time.Parse(time.RFC3339, "2026-09-30T16:30:00Z")
	require.NoError(t, err)
	require.Equal(t, 1.0, config.MultiplierAt(at))
	cloned := (ChannelModelPricing{TimePricing: config}).Clone()
	cloned.TimePricing.ExcludedDates[0] = "09-30"
	require.Equal(t, "10-01", config.ExcludedDates[0])
}

func TestChannelTimePricingExcludedDatesValidation(t *testing.T) {
	for _, date := range []string{"02-30", "13-01", "2026-02-29", "1-01", " 10-01", ""} {
		t.Run(date, func(t *testing.T) {
			config := &ChannelTimePricing{Timezone: "Asia/Shanghai", ExcludedDates: []string{date}, Periods: onePeriod()}
			require.ErrorContains(t, validateChannelTimePricing(config), "excluded date")
			require.Equal(t, 1.0, config.MultiplierAt(time.Date(2026, 12, 15, 2, 0, 0, 0, time.UTC)))
		})
	}
	for _, date := range []string{"02-29", "2028-02-29", "12-31"} {
		require.NoError(t, validateChannelTimePricing(&ChannelTimePricing{Timezone: "UTC", ExcludedDates: []string{date}, Periods: onePeriod()}))
	}
}

func TestChannelExcludedDatesBillingAndSchedule(t *testing.T) {
	cfg := &ChannelTimePricing{Timezone: "Asia/Shanghai", WeekdaysOnly: true, ExcludedDates: []string{"01-05", "10-01"}, Periods: onePeriod()}
	bs, resolver := newTokenCostTestEnv(t, PlatformAnthropic, sonnetChannelWithTimePricing(cfg), nil)
	group := enabledGroup(PlatformAnthropic)
	schedule, err := bs.ResolveContextPricingSchedule(context.Background(), resolver, ContextPricingScheduleInput{Model: "claude-sonnet-4", Group: group, Platform: PlatformAnthropic})
	require.NoError(t, err)
	require.NotNil(t, schedule.TimePricing, "an excluded probe anchor must not hide the schedule")
	require.Equal(t, cfg.ExcludedDates, schedule.TimePricing.ExcludedDates)
	require.Equal(t, 2.0, schedule.TimePricing.Periods[0].Multiplier)
	gid := group.ID
	resolved := resolver.Resolve(context.Background(), PricingInput{Model: "claude-sonnet-4", GroupID: &gid, Group: group})
	for _, tc := range []struct {
		day        int
		multiplier float64
	}{{1, 1}, {8, 2}} {
		cost, err := bs.CalculateTokenCostForRequest(TokenCostRequest{Ctx: context.Background(), Model: "claude-sonnet-4", Group: group, Tokens: UsageTokens{InputTokens: 1000}, RateMultiplier: 0.4, PricingAt: time.Date(2026, 10, tc.day, 2, 0, 0, 0, time.UTC), Resolver: resolver, Resolved: resolved})
		require.NoError(t, err)
		require.InDelta(t, 1000*2e-6*tc.multiplier*0.4, cost.ActualCost, 1e-12)
	}
}

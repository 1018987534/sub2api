package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

var dashboardSnapshotV2Cache = newSnapshotCache(30 * time.Second)

type dashboardSnapshotV2Stats struct {
	usagestats.DashboardStats
	usagestats.DashboardProfitStats
	Uptime int64 `json:"uptime"`
}

type dashboardSnapshotV2Response struct {
	GeneratedAt string `json:"generated_at"`

	StartDate   string `json:"start_date"`
	EndDate     string `json:"end_date"`
	Granularity string `json:"granularity"`

	Stats      *dashboardSnapshotV2Stats        `json:"stats,omitempty"`
	Trend      []usagestats.TrendDataPoint      `json:"trend,omitempty"`
	Models     []usagestats.ModelStat           `json:"models,omitempty"`
	Groups     []usagestats.GroupStat           `json:"groups,omitempty"`
	UsersTrend []usagestats.UserUsageTrendPoint `json:"users_trend,omitempty"`
}

type dashboardSnapshotV2Filters struct {
	AdminID               int64
	UserID                int64
	APIKeyID              int64
	AccountID             int64
	GroupID               int64
	Model                 string
	InstanceID            string
	IngressNodeID         string
	RequestType           *int16
	Stream                *bool
	NativeCompactionV2    *bool
	BillingType           *int8
	UpstreamModelMismatch *bool
}

type dashboardSnapshotV2CacheKey struct {
	WithdrawalFeeRatePercent float64 `json:"withdrawal_fee_rate_percent"`
	MonthlyServerCostUSD     float64 `json:"monthly_server_cost_usd"`
	ServerCostMonthDays      int     `json:"server_cost_month_days"`
	AdminID                  int64   `json:"admin_id"`
	StartTime                string  `json:"start_time"`
	EndTime                  string  `json:"end_time"`
	Granularity              string  `json:"granularity"`
	UserID                   int64   `json:"user_id"`
	APIKeyID                 int64   `json:"api_key_id"`
	AccountID                int64   `json:"account_id"`
	GroupID                  int64   `json:"group_id"`
	Model                    string  `json:"model"`
	InstanceID               string  `json:"instance_id"`
	IngressNodeID            string  `json:"ingress_node_id,omitempty"`
	RequestType              *int16  `json:"request_type"`
	Stream                   *bool   `json:"stream"`
	NativeCompactionV2       *bool   `json:"native_compaction_v2"`
	BillingType              *int8   `json:"billing_type"`
	UpstreamModelMismatch    *bool   `json:"upstream_model_mismatch"`
	IncludeStats             bool    `json:"include_stats"`
	IncludeTrend             bool    `json:"include_trend"`
	IncludeModels            bool    `json:"include_models"`
	IncludeGroups            bool    `json:"include_groups"`
	IncludeUsersTrend        bool    `json:"include_users_trend"`
	UsersTrendLimit          int     `json:"users_trend_limit"`
}

func (h *DashboardHandler) GetSnapshotV2(c *gin.Context) {
	startTime, endTime := parseTimeRange(c)
	granularity := strings.TrimSpace(c.DefaultQuery("granularity", "day"))
	if granularity != "hour" {
		granularity = "day"
	}

	includeStats := parseBoolQueryWithDefault(c.Query("include_stats"), true)
	includeTrend := parseBoolQueryWithDefault(c.Query("include_trend"), true)
	includeModels := parseBoolQueryWithDefault(c.Query("include_model_stats"), true)
	includeGroups := parseBoolQueryWithDefault(c.Query("include_group_stats"), false)
	includeUsersTrend := parseBoolQueryWithDefault(c.Query("include_users_trend"), false)
	usersTrendLimit := 12
	if raw := strings.TrimSpace(c.Query("users_trend_limit")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 && parsed <= 50 {
			usersTrendLimit = parsed
		}
	}

	filters, err := parseDashboardSnapshotV2Filters(c)
	if err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	var profitSettings service.DashboardProfitSettings
	if includeStats {
		subject, ok := middleware.GetAuthSubjectFromContext(c)
		if !ok || subject.UserID <= 0 {
			response.Error(c, http.StatusUnauthorized, "Authentication required")
			return
		}
		filters.AdminID = subject.UserID
		settings, err := h.dashboardService.GetDashboardProfitSettings(c.Request.Context())
		if err != nil {
			response.Error(c, 500, "Failed to get dashboard profit settings")
			return
		}
		profitSettings = *settings
	}

	keyRaw, _ := json.Marshal(dashboardSnapshotV2CacheKey{
		WithdrawalFeeRatePercent: profitSettings.WithdrawalFeeRatePercent,
		MonthlyServerCostUSD:     profitSettings.MonthlyServerCostUSD,
		ServerCostMonthDays:      profitSettings.MonthDays,
		AdminID:                  filters.AdminID,
		StartTime:                startTime.UTC().Format(time.RFC3339),
		EndTime:                  endTime.UTC().Format(time.RFC3339),
		Granularity:              granularity,
		UserID:                   filters.UserID,
		APIKeyID:                 filters.APIKeyID,
		AccountID:                filters.AccountID,
		GroupID:                  filters.GroupID,
		Model:                    filters.Model,
		InstanceID:               filters.InstanceID,
		IngressNodeID:            filters.IngressNodeID,
		RequestType:              filters.RequestType,
		Stream:                   filters.Stream,
		NativeCompactionV2:       filters.NativeCompactionV2,
		BillingType:              filters.BillingType,
		UpstreamModelMismatch:    filters.UpstreamModelMismatch,
		IncludeStats:             includeStats,
		IncludeTrend:             includeTrend,
		IncludeModels:            includeModels,
		IncludeGroups:            includeGroups,
		IncludeUsersTrend:        includeUsersTrend,
		UsersTrendLimit:          usersTrendLimit,
	})
	cacheKey := string(keyRaw)

	cached, hit, err := dashboardSnapshotV2Cache.GetOrLoad(cacheKey, func() (any, error) {
		return h.buildSnapshotV2Response(
			c.Request.Context(),
			startTime,
			endTime,
			granularity,
			filters,
			includeStats,
			includeTrend,
			includeModels,
			includeGroups,
			includeUsersTrend,
			usersTrendLimit,
		)
	})
	if err != nil {
		response.Error(c, 500, err.Error())
		return
	}
	if cached.ETag != "" {
		c.Header("ETag", cached.ETag)
		c.Header("Vary", "If-None-Match")
		if ifNoneMatchMatched(c.GetHeader("If-None-Match"), cached.ETag) {
			c.Status(http.StatusNotModified)
			return
		}
	}
	c.Header("X-Snapshot-Cache", cacheStatusValue(hit))
	response.Success(c, cached.Payload)
}

func (h *DashboardHandler) buildSnapshotV2Response(
	ctx context.Context,
	startTime, endTime time.Time,
	granularity string,
	filters *dashboardSnapshotV2Filters,
	includeStats, includeTrend, includeModels, includeGroups, includeUsersTrend bool,
	usersTrendLimit int,
) (*dashboardSnapshotV2Response, error) {
	resp := &dashboardSnapshotV2Response{
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		StartDate:   startTime.Format("2006-01-02"),
		EndDate:     endTime.Add(-24 * time.Hour).Format("2006-01-02"),
		Granularity: granularity,
	}

	if includeStats {
		stats, err := h.dashboardService.GetDashboardStats(ctx)
		if err != nil {
			return nil, errors.New("failed to get dashboard statistics")
		}
		profit, err := h.dashboardService.GetDashboardProfitStats(ctx, filters.AdminID, stats)
		if err != nil {
			return nil, errors.New("failed to get dashboard profit statistics")
		}
		resp.Stats = &dashboardSnapshotV2Stats{
			DashboardStats:       *stats,
			DashboardProfitStats: *profit,
			Uptime:               int64(time.Since(h.startTime).Seconds()),
		}
	}

	if includeTrend {
		trend, _, err := h.getUsageTrendCached(
			ctx,
			startTime,
			endTime,
			granularity,
			filters.UserID,
			filters.APIKeyID,
			filters.AccountID,
			filters.GroupID,
			filters.Model,
			filters.InstanceID,
			filters.IngressNodeID,
			filters.RequestType,
			filters.Stream,
			filters.NativeCompactionV2,
			filters.BillingType,
			filters.UpstreamModelMismatch,
		)
		if err != nil {
			return nil, errors.New("failed to get usage trend")
		}
		resp.Trend = trend
	}

	if includeModels {
		models, _, err := h.getModelStatsCached(
			ctx,
			startTime,
			endTime,
			filters.UserID,
			filters.APIKeyID,
			filters.AccountID,
			filters.GroupID,
			filters.Model,
			usagestats.ModelSourceRequested,
			filters.InstanceID,
			filters.IngressNodeID,
			filters.RequestType,
			filters.Stream,
			filters.NativeCompactionV2,
			filters.BillingType,
			filters.UpstreamModelMismatch,
		)
		if err != nil {
			return nil, errors.New("failed to get model statistics")
		}
		resp.Models = models
	}

	if includeGroups {
		groups, _, err := h.getGroupStatsCached(
			ctx,
			startTime,
			endTime,
			filters.UserID,
			filters.APIKeyID,
			filters.AccountID,
			filters.GroupID,
			filters.Model,
			filters.InstanceID,
			filters.IngressNodeID,
			filters.RequestType,
			filters.Stream,
			filters.NativeCompactionV2,
			filters.BillingType,
			filters.UpstreamModelMismatch,
		)
		if err != nil {
			return nil, errors.New("failed to get group statistics")
		}
		resp.Groups = groups
	}

	if includeUsersTrend {
		usersTrend, _, err := h.getUserUsageTrendCached(ctx, startTime, endTime, granularity, usersTrendLimit, "tokens")
		if err != nil {
			return nil, errors.New("failed to get user usage trend")
		}
		resp.UsersTrend = usersTrend
	}

	return resp, nil
}

func parseDashboardSnapshotV2Filters(c *gin.Context) (*dashboardSnapshotV2Filters, error) {
	filters := &dashboardSnapshotV2Filters{
		Model:         strings.TrimSpace(c.Query("model")),
		InstanceID:    strings.TrimSpace(c.Query("instance_id")),
		IngressNodeID: strings.TrimSpace(c.Query("ingress_node_id")),
	}

	if userIDStr := strings.TrimSpace(c.Query("user_id")); userIDStr != "" {
		id, err := strconv.ParseInt(userIDStr, 10, 64)
		if err != nil {
			return nil, err
		}
		filters.UserID = id
	}
	if apiKeyIDStr := strings.TrimSpace(c.Query("api_key_id")); apiKeyIDStr != "" {
		id, err := strconv.ParseInt(apiKeyIDStr, 10, 64)
		if err != nil {
			return nil, err
		}
		filters.APIKeyID = id
	}
	if accountIDStr := strings.TrimSpace(c.Query("account_id")); accountIDStr != "" {
		id, err := strconv.ParseInt(accountIDStr, 10, 64)
		if err != nil {
			return nil, err
		}
		filters.AccountID = id
	}
	if groupIDStr := strings.TrimSpace(c.Query("group_id")); groupIDStr != "" {
		id, err := strconv.ParseInt(groupIDStr, 10, 64)
		if err != nil {
			return nil, err
		}
		filters.GroupID = id
	}

	if requestTypeStr := strings.TrimSpace(c.Query("request_type")); requestTypeStr != "" {
		parsed, err := service.ParseUsageRequestType(requestTypeStr)
		if err != nil {
			return nil, err
		}
		value := int16(parsed)
		filters.RequestType = &value
	} else if streamStr := strings.TrimSpace(c.Query("stream")); streamStr != "" {
		streamVal, err := strconv.ParseBool(streamStr)
		if err != nil {
			return nil, err
		}
		filters.Stream = &streamVal
	}

	if nativeCompactionV2Str := strings.TrimSpace(c.Query("native_compaction_v2")); nativeCompactionV2Str != "" {
		value, err := strconv.ParseBool(nativeCompactionV2Str)
		if err != nil {
			return nil, err
		}
		filters.NativeCompactionV2 = &value
	}

	if billingTypeStr := strings.TrimSpace(c.Query("billing_type")); billingTypeStr != "" {
		v, err := strconv.ParseInt(billingTypeStr, 10, 8)
		if err != nil {
			return nil, err
		}
		bt := int8(v)
		filters.BillingType = &bt
	}

	if mismatchStr := strings.TrimSpace(c.Query("upstream_model_mismatch")); mismatchStr != "" {
		value, err := strconv.ParseBool(mismatchStr)
		if err != nil {
			return nil, err
		}
		filters.UpstreamModelMismatch = &value
	}

	return filters, nil
}

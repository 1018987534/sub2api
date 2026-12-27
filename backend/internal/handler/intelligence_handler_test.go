package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/intelligence"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type intelligenceMonitorRepo struct {
	service.ChannelMonitorV2Repository
	cfg service.ChannelMonitorV2Config
}

func (r *intelligenceMonitorRepo) GetConfig(context.Context) (*service.ChannelMonitorV2Config, error) {
	return &r.cfg, nil
}

type intelligenceHistoryStore struct {
	intelligence.Store
	requested      []int64
	keys           []intelligence.ProbeKey
	limit          int
	since          time.Time
	recordID       int64
	record         *intelligence.Record
	degraded       []intelligence.Record
	degradedBefore int64
	degradedLimit  int
	err            error
}

func (s *intelligenceHistoryStore) DegradedHistory(_ context.Context, before int64, limit int) ([]intelligence.Record, error) {
	s.degradedBefore, s.degradedLimit = before, limit
	return s.degraded, s.err
}

func (s *intelligenceHistoryStore) Configs(context.Context) ([]intelligence.Config, error) {
	c := intelligence.DefaultConfig(1)
	c.Model = "configured-model"
	c.ReasoningEffort = "high"
	additional := c
	additional.ProbeID, additional.Model, additional.IntervalMinutes = 17, "second-model", 15
	additional.Enabled = true
	pending := c
	pending.ProbeID, pending.Model = 18, "pending-model"
	return []intelligence.Config{c, additional, pending, intelligence.DefaultConfig(2), intelligence.DefaultConfig(3)}, nil
}
func (s *intelligenceHistoryStore) Timelines(_ context.Context, configs []intelligence.Config, since time.Time, limit int) (map[intelligence.ProbeKey][]intelligence.TimelineRecord, error) {
	s.limit, s.since = limit, since
	for _, c := range configs {
		s.keys = append(s.keys, c.Key())
	}
	return map[intelligence.ProbeKey][]intelligence.TimelineRecord{
		{GroupID: 1}:              {{ID: 1, GroupID: 1, Status: "normal"}},
		{GroupID: 1, ProbeID: 17}: {{ID: 2, GroupID: 1, Status: "degraded"}},
	}, s.err
}

func (s *intelligenceHistoryStore) Record(_ context.Context, groupID, id int64, since time.Time) (intelligence.Record, error) {
	s.requested = append(s.requested, groupID)
	s.recordID, s.since = id, since
	if s.err != nil {
		return intelligence.Record{}, s.err
	}
	if s.record != nil && s.record.ID == id && s.record.GroupID == groupID {
		return *s.record, nil
	}
	return intelligence.Record{}, sql.ErrNoRows
}

func TestIntelligenceDegradedHistoryAdminOnlyAndPaged(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		auth        bool
		role, query string
		code        int
	}{
		{false, "", "", 401},
		{true, service.RoleUser, "", 403},
		{true, service.RoleAdmin, "?before_id=-1", 400},
		{true, service.RoleAdmin, "?before_id=oops", 400},
		{true, service.RoleAdmin, "?before_id=400", 200},
	} {
		s := &intelligenceHistoryStore{}
		for i := 0; i < 25; i++ {
			s.degraded = append(s.degraded, intelligence.Record{ID: int64(500 - i), GroupID: 7, AccountID: 88, AccountName: "fixture-account", Status: "degraded", Paused: true, CheckedAt: time.Now()})
		}
		h := &IntelligenceHandler{store: s}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/degraded/history"+tc.query, nil)
		if tc.auth {
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
		}
		c.Set(string(middleware.ContextKeyUserRole), tc.role)
		h.DegradedHistory(c)
		require.Equal(t, tc.code, w.Code)
		if tc.code == 200 {
			require.EqualValues(t, 400, s.degradedBefore)
			require.Equal(t, 25, s.degradedLimit)
			require.Contains(t, w.Body.String(), "fixture-account")
			require.Contains(t, w.Body.String(), "has_more")
		} else {
			require.Equal(t, int64(0), s.degradedBefore)
		}
	}
}

type intelligencePauseSettingsRepo struct {
	service.SettingRepository
	value string
}

func (r *intelligencePauseSettingsRepo) GetValue(context.Context, string) (string, error) {
	if r.value == "" {
		return "", service.ErrSettingNotFound
	}
	return r.value, nil
}

func (r *intelligencePauseSettingsRepo) Set(_ context.Context, _ string, value string) error {
	r.value = value
	return nil
}

func TestIntelligencePauseThresholdConfig(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &intelligencePauseSettingsRepo{}
	h := &IntelligenceHandler{store: &intelligenceHistoryStore{}, settings: service.NewSettingService(repo, nil)}
	r := gin.New()
	r.GET("/config", h.Configs)
	r.PUT("/protection", h.UpdatePauseThreshold)
	request := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		return w
	}
	read := func(want int) {
		t.Helper()
		w := request(http.MethodGet, "/config", "")
		require.Equal(t, http.StatusOK, w.Code)
		var result struct {
			Data struct {
				PauseThreshold    int                   `json:"pause_threshold"`
				MaxPauseThreshold int                   `json:"max_pause_threshold"`
				Items             []intelligence.Config `json:"items"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
		require.Equal(t, want, result.Data.PauseThreshold)
		require.Equal(t, intelligence.MaxPauseThreshold, result.Data.MaxPauseThreshold)
		require.NotEmpty(t, result.Data.Items)
	}
	read(1)
	require.Empty(t, repo.value)
	w := request(http.MethodPut, "/protection", `{"pause_threshold":3}`)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"pause_threshold":3`)
	read(3)
	for _, input := range []string{`{}`, `{"pause_threshold":null}`, `{"pause_threshold":0}`, `{"pause_threshold":-1}`, `{"pause_threshold":101}`, `{"pause_threshold":1.5}`, `{"pause_threshold":"2"}`} {
		require.Equal(t, http.StatusBadRequest, request(http.MethodPut, "/protection", input).Code, input)
	}
	read(3)
	require.Equal(t, http.StatusOK, request(http.MethodPut, "/protection", `{"pause_threshold":100}`).Code)
	read(100)
	require.Equal(t, http.StatusOK, request(http.MethodPut, "/protection", `{"pause_threshold":1}`).Code)
	read(1)
}

func TestIntelligenceStatusAuthorizationAndRedaction(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &intelligenceHistoryStore{}
	repo := &intelligenceMonitorRepo{cfg: service.ChannelMonitorV2Config{Enabled: true, GroupIDs: []int64{1, 2, 3}, Platforms: []service.ChannelMonitorV2PlatformConfig{{Platform: "openai", Enabled: true}}}}
	h := &IntelligenceHandler{store: store, monitor: service.NewChannelMonitorV2Service(repo), access: &channelMonitorV2GroupAuthorizerStub{groups: []service.Group{{ID: 1, Platform: "openai"}, {ID: 3, Platform: "anthropic"}}}}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/status?group_id=1&group_id=2&group_id=3", nil)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 99})
	h.Status(c)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, []intelligence.ProbeKey{{GroupID: 1}, {GroupID: 1, ProbeID: 17}, {GroupID: 1, ProbeID: 18}}, store.keys)
	body := w.Body.String()
	for _, secret := range []string{"secret", "prompt", "answer", "api_key_id", "updated_by", "account_id", "paused", "private-request", `"config":`} {
		require.NotContains(t, body, secret)
	}
	var decoded struct {
		Data struct {
			Groups        map[string][]intelligence.Record
			Metadata      map[string]intelligenceDisplayMetadata
			Models        map[string][]intelligenceModelTimeline
			WindowMinutes int `json:"window_minutes"`
			RecordLimit   int `json:"record_limit"`
		}
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &decoded))
	require.Equal(t, 7*24*60, decoded.Data.WindowMinutes)
	require.Equal(t, 60, decoded.Data.RecordLimit)
	require.Equal(t, 60, store.limit)
	require.WithinDuration(t, time.Now().Add(-7*24*time.Hour), store.since, 5*time.Second)
	require.Len(t, decoded.Data.Groups, 1)
	require.Equal(t, map[string]intelligenceDisplayMetadata{"1": {Model: "configured-model", ReasoningEffort: "high", Protocol: "responses", IntervalMinutes: 10, Detector: intelligence.DetectorDubias}}, decoded.Data.Metadata)
	require.Equal(t, "normal", decoded.Data.Groups["1"][0].Status)
	require.Len(t, decoded.Data.Models, 1)
	require.Len(t, decoded.Data.Models["1"], 2)
	require.Equal(t, "second-model", decoded.Data.Models["1"][0].Model)
	require.Equal(t, 15, decoded.Data.Models["1"][0].IntervalMinutes)
	require.Equal(t, "degraded", decoded.Data.Models["1"][0].Records[0].Status)
	require.Equal(t, []intelligence.TimelineRecord{}, decoded.Data.Models["1"][1].Records)
}
func TestIntelligenceStatusRejectsUnauthorizedAndDisabled(t *testing.T) {
	repo := &intelligenceMonitorRepo{}
	h := &IntelligenceHandler{monitor: service.NewChannelMonitorV2Service(repo), access: &channelMonitorV2GroupAuthorizerStub{}}
	for _, authenticated := range []bool{false, true} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/status?group_id=1", nil)
		expected := http.StatusUnauthorized
		if authenticated {
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 99})
			expected = http.StatusForbidden
		}
		h.Status(c)
		require.Equal(t, expected, w.Code)
	}
}
func TestIntelligenceRejectsInvalidGroupAndCursor(t *testing.T) {
	for _, tc := range []struct{ id, url string }{{"0", "/history"}, {"1", "/history?before_id=-1"}, {"1", "/history?before_id=no"}} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Params = gin.Params{{Key: "groupID", Value: tc.id}}
		c.Request = httptest.NewRequest("GET", tc.url, nil)
		(&IntelligenceHandler{}).History(c)
		require.Equal(t, 400, w.Code)
	}
}

func TestIntelligenceRecordDetailReturnsSavedMetadataWithoutPrivateFields(t *testing.T) {
	for _, status := range []string{"normal", "degraded", "error"} {
		t.Run(status, func(t *testing.T) {
			cfg := intelligence.DefaultConfig(1)
			cfg.ProbeID = 17
			cfg.Model, cfg.ReasoningEffort, cfg.Prompt = "saved-model", "high", "private prompt"
			cfg.APIKeyID, cfg.UpdatedBy = 123, 456
			store := &intelligenceHistoryStore{record: &intelligence.Record{
				ID: 42, GroupID: 1, Status: status, Answer: "完整回答：21\n保留推导",
				CheckedAt: time.Now(), DurationMS: 12345, AccountID: 99, Paused: true,
				RequestID: "private-request", Error: "private error", Config: &cfg,
			}}
			repo := &intelligenceMonitorRepo{cfg: service.ChannelMonitorV2Config{Enabled: true, Platforms: []service.ChannelMonitorV2PlatformConfig{{Platform: "openai", Enabled: true}}}}
			h := &IntelligenceHandler{store: store, monitor: service.NewChannelMonitorV2Service(repo), access: &channelMonitorV2GroupAuthorizerStub{groups: []service.Group{{ID: 1, Platform: "openai"}}}}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("GET", "/intelligence-checks/1/records/42", nil)
			c.Params = gin.Params{{Key: "groupID", Value: "1"}, {Key: "recordID", Value: "42"}}
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 99})
			h.RecordDetail(c)
			require.Equal(t, http.StatusOK, w.Code)
			var body struct{ Data map[string]any }
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.Equal(t, map[string]any{"id": float64(42), "group_id": float64(1), "status": status, "answer": "Dubias 指纹检测：无有效结果。", "detector": intelligence.DetectorDubias, "model": "saved-model", "reasoning_effort": "high",
				"checked_at": store.record.CheckedAt.Format(time.RFC3339Nano), "duration_ms": float64(12345), "protocol": "responses"}, body.Data)
			require.Equal(t, []int64{1}, store.requested)
			require.Equal(t, int64(42), store.recordID)
			require.WithinDuration(t, time.Now().Add(-7*24*time.Hour), store.since, 5*time.Second)
			for _, private := range []string{"private", "account_id", "paused", "api_key_id", "updated_by", "config"} {
				require.NotContains(t, w.Body.String(), private)
			}
		})
	}
}

func TestIntelligenceRecordDetailReturnsReviewedSampleEvidence(t *testing.T) {
	cfg := intelligence.DefaultConfig(1)
	cfg.Model = "gpt-6.1-sol"
	store := &intelligenceHistoryStore{record: &intelligence.Record{
		ID: 42, GroupID: 1, Status: "error", Config: &cfg, CheckedAt: time.Now(), DurationMS: 12345,
		Answer: "private-provider sk-secret", Error: "sample_failed",
		Fingerprint: &intelligence.DubiasResult{Detector: intelligence.DetectorDubias,
			Reason: "sample_failed", Samples: []intelligence.DubiasSample{{AccountID: 99, Prompt: "private prompt", Answer: "private answer", ExpectedCount: 315, RequestID: "private-request", ErrorCode: "http_error", HTTPStatus: 429, Retries: []intelligence.DubiasRetry{{HTTPStatus: 503, RequestID: "private-retry", DelayMS: 1234}}}},
		},
	}}
	repo := &intelligenceMonitorRepo{cfg: service.ChannelMonitorV2Config{Enabled: true, Platforms: []service.ChannelMonitorV2PlatformConfig{{Platform: "openai", Enabled: true}}}}
	h := &IntelligenceHandler{store: store, monitor: service.NewChannelMonitorV2Service(repo), access: &channelMonitorV2GroupAuthorizerStub{groups: []service.Group{{ID: 1, Platform: "openai"}}}}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/intelligence-checks/1/records/42", nil)
	c.Params = gin.Params{{Key: "groupID", Value: "1"}, {Key: "recordID", Value: "42"}}
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 99})
	h.RecordDetail(c)
	require.Equal(t, http.StatusOK, w.Code)
	var body struct{ Data map[string]any }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.ElementsMatch(t, []string{"id", "group_id", "status", "model", "reasoning_effort", "answer", "checked_at", "duration_ms", "protocol", "fingerprint", "detector"}, mapKeys(body.Data))
	require.Equal(t, "error", body.Data["status"])
	require.Equal(t, cfg.Model, body.Data["model"])
	fingerprint, ok := body.Data["fingerprint"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "采样未完成，本轮无法判定。", fingerprint["message"])
	samples, ok := fingerprint["samples"].([]any)
	require.True(t, ok)
	require.Len(t, samples, 1)
	sample, ok := samples[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "withheld", sample["answer_state"])
	require.Equal(t, "本题请求受到限流，未取得回答。", sample["message"])
	require.Equal(t, float64(1), sample["retry_count"])
	require.NotContains(t, w.Body.String(), "retries")
	require.NotContains(t, w.Body.String(), "delay_ms")
	require.Equal(t, float64(315), sample["expected_count"])
	for _, private := range []string{"private", "sk-secret", "http_error", "http_status", "account_id", "request_id", "prompt", "config", "sdk_revision", "data_sha256", "expected_model", "results"} {
		require.NotContains(t, w.Body.String(), private)
	}
}

func mapKeys(value map[string]any) []string {
	keys := make([]string, 0, len(value))
	for key := range value {
		keys = append(keys, key)
	}
	return keys
}

func TestIntelligenceRecordDetailRejectsUnavailableRecordsAndGroups(t *testing.T) {
	for _, tc := range []struct {
		name, group, record                    string
		unauthenticated, disabled, hiddenGroup bool
		storeError                             error
		status                                 int
	}{
		{name: "unauthenticated", group: "1", record: "1", unauthenticated: true, status: 401},
		{name: "disabled", group: "1", record: "1", disabled: true, status: 403},
		{name: "other user group", group: "2", record: "1", status: 404},
		{name: "disabled platform", group: "3", record: "1", status: 404},
		{name: "hidden monitor group", group: "1", record: "1", hiddenGroup: true, status: 404},
		{name: "invalid group", group: "0", record: "1", status: 400},
		{name: "invalid record", group: "1", record: "0", status: 400},
		{name: "cursor overflow", group: "1", record: "9223372036854775807", status: 400},
		{name: "missing exact record", group: "1", record: "2", status: 404},
		{name: "database error", group: "1", record: "1", storeError: errors.New("db unavailable"), status: 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &intelligenceHistoryStore{err: tc.storeError}
			cfg := service.ChannelMonitorV2Config{Enabled: !tc.disabled, Platforms: []service.ChannelMonitorV2PlatformConfig{{Platform: "openai", Enabled: true}}}
			if tc.hiddenGroup {
				cfg.GroupIDs = []int64{2}
			}
			repo := &intelligenceMonitorRepo{cfg: cfg}
			h := &IntelligenceHandler{store: store, monitor: service.NewChannelMonitorV2Service(repo), access: &channelMonitorV2GroupAuthorizerStub{groups: []service.Group{{ID: 1, Platform: "openai"}, {ID: 3, Platform: "anthropic"}}}}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("GET", "/intelligence-checks/"+tc.group+"/records/"+tc.record, nil)
			c.Params = gin.Params{{Key: "groupID", Value: tc.group}, {Key: "recordID", Value: tc.record}}
			if !tc.unauthenticated {
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 99})
			}
			h.RecordDetail(c)
			require.Equal(t, tc.status, w.Code)
			require.NotContains(t, w.Body.String(), "secret answer")
			if tc.status != 500 && tc.name != "missing exact record" {
				require.Empty(t, store.requested)
			}
		})
	}
}

func TestIntelligenceScheduleScopeAndPermissions(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		role, group, query string
		code               int
	}{
		{"", "1", "", 401}, {service.RoleUser, "1", "", 403}, {service.RoleAdmin, "0", "", 400}, {service.RoleAdmin, "1", "?probe_id=bad", 400},
		{service.RoleAdmin, "1", "?probe_id=-1", 400}, {service.RoleAdmin, "2", "?probe_id=17", 404}, {service.RoleAdmin, "1", "?probe_id=5", 404},
		{service.RoleAdmin, "1", "?probe_id=17&model=invalid", 200}, {service.RoleAdmin, "1", "", 200},
	} {
		h := &IntelligenceHandler{groups: &intelligencePickerGroups{group: &service.Group{ID: 1, Name: "不降智", Platform: service.PlatformOpenAI, Status: service.StatusActive}}}
		consulted, planned := false, false
		h.scheduleConfig = func(_ context.Context, k intelligence.ProbeKey) (intelligence.Config, error) {
			consulted = true
			c := intelligence.DefaultConfig(1)
			c.APIKeyID = 58585
			c.UpdatedBy = 91919
			if k.ProbeID != 0 && k.ProbeID != 17 {
				return intelligence.Config{}, sql.ErrNoRows
			}
			c.ProbeID = k.ProbeID
			return c, nil
		}
		h.previewSchedule = func(_ context.Context, c intelligence.Config, g *service.Group) ([]service.IntelligenceScheduleEntry, error) {
			planned = true
			require.Equal(t, g.ID, c.GroupID)
			require.Equal(t, intelligence.DefaultConfig(1).Model, c.Model)
			if tc.query != "" {
				require.EqualValues(t, 17, c.ProbeID)
			}
			return []service.IntelligenceScheduleEntry{{AccountName: "fixture-name", DubiasSelection: intelligence.DubiasSelection{Reason: "first_active", ActiveUsers: 4, RotationPosition: 1}}}, nil
		}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/schedule"+tc.query, nil)
		c.Params = gin.Params{{Key: "groupID", Value: tc.group}}
		if tc.role != "" {
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
			c.Set(string(middleware.ContextKeyUserRole), tc.role)
		}
		h.Schedule(c)
		require.Equal(t, tc.code, w.Code)
		require.Equal(t, tc.code == 200, planned)
		if tc.code == 400 || tc.code == 401 || tc.code == 403 {
			require.False(t, consulted)
		}
		require.Contains(t, w.Header().Get("Cache-Control"), "no-store")
		if planned {
			require.Contains(t, w.Body.String(), "fixture-name")
			require.Contains(t, w.Body.String(), "first_active")
		} else {
			require.NotContains(t, w.Body.String(), "fixture-name")
		}
		for _, private := range []string{"account_id", "user_id", "api_key", "updated_by", "58585", "91919", "invalid-model"} {
			require.NotContains(t, w.Body.String(), private)
		}
	}
}

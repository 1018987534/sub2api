package handler

import (
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLotteryRewardRecordsRejectUnauthenticatedAndInvalidFilters(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := NewLotteryHandler(&service.LotteryService{}, nil)
	for _, tc := range []struct {
		query         string
		authenticated bool
		code          int
	}{
		{"", false, 401},
		{"?status=all", true, 400},
		{"?search=" + strings.Repeat("x", 201), true, 400},
	} {
		record := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(record)
		c.Request = httptest.NewRequest("GET", "/api/v1/admin/lottery/rewards"+tc.query, nil)
		if tc.authenticated {
			c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 1})
		}
		handler.AdminRewardRecords(c)
		require.Equal(t, tc.code, record.Code)
	}
}

func TestLotteryRewardRangeAndClaimRejectInvalidRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := NewLotteryHandler(&service.LotteryService{}, nil)
	for _, tc := range []struct {
		query         string
		authenticated bool
		code          int
	}{
		{"", false, 401},
		{"", true, 400},
		{"?start_at=2026-12-01&end_at=2026-12-02", true, 400},
		{"?start_at=2026-12-03T00:00:00Z&end_at=2026-12-02T00:00:00Z", true, 400},
	} {
		record := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(record)
		c.Request = httptest.NewRequest("GET", "/api/v1/admin/lottery/reward-users"+tc.query, nil)
		if tc.authenticated {
			c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 1})
		}
		handler.AdminRewardUsers(c)
		require.Equal(t, tc.code, record.Code)
	}
	for _, tc := range []struct {
		id            string
		authenticated bool
		code          int
	}{{"1", false, 401}, {"0", true, 400}, {"-1", true, 400}, {"abc", true, 400}, {"9223372036854775808", true, 400}} {
		record := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(record)
		c.Request = httptest.NewRequest("POST", "/api/v1/lottery/rewards/"+tc.id+"/claim", nil)
		c.Params = gin.Params{{Key: "id", Value: tc.id}}
		if tc.authenticated {
			c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 1})
		}
		handler.ClaimReward(c)
		require.Equal(t, tc.code, record.Code)
	}
}

func TestLotteryRewardRejectsUnauthenticatedAndInvalidRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := &LotteryHandler{}
	for _, tc := range []struct {
		body          string
		authenticated bool
		code          int
	}{
		{`{"request_id":"reward-test-00001","user_ids":[2],"amount":5}`, false, 401},
		{`{}`, true, 400},
		{`{"request_id":"reward-test-00001","user_ids":[],"amount":5}`, true, 400},
		{`{"request_id":"reward-test-00001","user_ids":[0],"amount":5}`, true, 400},
		{`{"request_id":"reward-test-00001","user_ids":[2],"amount":-1}`, true, 400},
		{`{"request_id":"reward-test-00001","user_ids":[2],"amount":1000001}`, true, 400},
	} {
		record := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(record)
		c.Request = httptest.NewRequest("POST", "/api/v1/admin/lottery/rewards", strings.NewReader(tc.body))
		c.Request.Header.Set("Content-Type", "application/json")
		if tc.authenticated {
			c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 1})
		}
		handler.AdminAwardGoodStudents(c)
		require.Equal(t, tc.code, record.Code, tc.body)
	}
}

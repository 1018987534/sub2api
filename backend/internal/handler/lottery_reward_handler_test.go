package handler

import (
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"net/http/httptest"
	"strings"
	"testing"
)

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

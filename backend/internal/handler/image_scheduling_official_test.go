//go:build unit

package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type imageSchedulingRetryUpstream struct {
	service.HTTPUpstream
	calls atomic.Int64
}

func (u *imageSchedulingRetryUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.calls.Add(1)
	return nil, io.ErrUnexpectedEOF
}

func TestImageSchedulingOfficialRetryDoesNotReuseCrossRequestLease(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	repo := openAIImagesFailoverAccountRepo{accounts: []service.Account{{ID: 1, Name: "fixture", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Credentials: map[string]any{"api_key": "fixture-key", "base_url": "https://fixture.example/v1"}}}}
	upstream := &imageSchedulingRetryUpstream{}
	gateway := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, cfg, nil, nil, service.NewBillingService(cfg, nil), nil, nil, upstream, service.NewDeferredService(repo, nil, time.Minute), nil, nil, nil, nil, nil, nil, nil)
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
	for i := 1; i <= 2; i++ {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = nativeImageRequest(t, "/v1/images/edits", false)
		c.Request.Header.Set("Idempotency-Key", "same-fixture-operation")
		group := &service.Group{ID: 1, Platform: service.PlatformOpenAI, AllowImageGeneration: true}
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 1, UserID: 1, GroupID: &group.ID, Group: group, User: &service.User{ID: 1}})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
		h.Images(c)
		require.True(t, gjson.ValidBytes(rec.Body.Bytes()), rec.Body.String())
		require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
		require.EqualValues(t, i, upstream.calls.Load(), "each new submission must reach upstream under the official scheduling contract")
		require.NotContains(t, rec.Body.String(), "image_outcome_unknown")
		require.NotContains(t, rec.Body.String(), "image_in_progress")
		t.Logf("PROBE request=%d status=%d upstream_calls=%d code=%q message=%q", i, rec.Code, upstream.calls.Load(), gjson.GetBytes(rec.Body.Bytes(), "error.code").String(), gjson.GetBytes(rec.Body.Bytes(), "error.message").String())
	}
}

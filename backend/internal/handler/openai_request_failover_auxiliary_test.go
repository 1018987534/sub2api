//go:build unit

package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type requestFailoverAuxiliaryUpstream struct {
	service.HTTPUpstream
	calls          []int64
	successAccount int64
	successBody    string
	failureMode    string
}

type requestFailoverReadErrorBody struct{}

func (*requestFailoverReadErrorBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (*requestFailoverReadErrorBody) Close() error             { return nil }

func (u *requestFailoverAuxiliaryUpstream) Do(_ *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.calls = append(u.calls, accountID)
	if accountID != u.successAccount {
		if u.failureMode == "connect" {
			return nil, syscall.ECONNREFUSED
		}
		if u.failureMode == "eof" {
			return nil, io.ErrUnexpectedEOF
		}
		if u.failureMode == "read" {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: &requestFailoverReadErrorBody{}}, nil
		}
	}
	status := http.StatusInternalServerError
	body := "{\"error\":{\"type\":\"server_error\",\"message\":\"unavailable\"}}"
	if accountID == u.successAccount {
		status, body = http.StatusOK, u.successBody
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestOpenAIRequestFailoverAuxiliaryEntrypoints(t *testing.T) {
	for _, endpoint := range []string{"/v1/images/generations", "/v1/alpha/search"} {
		for _, failureMode := range []string{"http500", "connect", "read", "eof"} {
			for _, clientRetry := range []bool{false, true} {
				name := endpoint + "/" + failureMode + "/server"
				if clientRetry {
					name = endpoint + "/" + failureMode + "/client"
				}
				t.Run(name, func(t *testing.T) {
					unknown := endpoint == "/v1/images/generations" && (failureMode == "read" || failureMode == "eof")
					success := alphaSearchSuccess
					body := "{\"model\":\"gpt-5.6-sol\",\"commands\":{\"search_query\":[{\"q\":\"news\"}]}}"
					if endpoint == "/v1/images/generations" {
						success = "{\"created\":1,\"data\":[{\"b64_json\":\"aW1hZ2U=\"}]}"
						body = "{\"model\":\"gpt-image-1\",\"prompt\":\"draw a cat\"}"
					}
					upstream := &requestFailoverAuxiliaryUpstream{successAccount: 2, successBody: success, failureMode: failureMode}
					accounts := []service.Account{newPinnedCodexAccount(1, service.StatusActive, true, false), newPinnedCodexAccount(2, service.StatusActive, true, false)}
					for i := range accounts {
						accounts[i].Concurrency = 0
						accounts[i].Credentials["pool_mode"] = true
						accounts[i].Credentials["pool_mode_retry_count"] = 3
					}
					cfg := &config.Config{RunMode: config.RunModeSimple}
					repo := &openAIWSFailoverHandlerAccountRepoStub{accounts: accounts}
					gateway := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil, cfg, nil, nil, nil, nil, nil, upstream, nil, nil, nil, nil, nil, nil, nil, nil)
					billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
					t.Cleanup(billing.Stop)
					h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
					h.maxAccountSwitches = 50
					attempts := 1
					if clientRetry {
						h.maxAccountSwitches = 0
						attempts = 2
					}
					for i := 0; i < attempts; i++ {
						rec := httptest.NewRecorder()
						c, _ := gin.CreateTestContext(rec)
						c.Request = httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
						c.Request.Header.Set("Content-Type", "application/json")
						c.Request.Header.Set("session_id", "auxiliary-rotation")
						group := &service.Group{ID: 42, Platform: service.PlatformOpenAI, AllowImageGeneration: true}
						c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 99, GroupID: &group.ID, Group: group, User: &service.User{ID: 100}})
						c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 100})
						if endpoint == "/v1/images/generations" {
							h.Images(c)
						} else {
							h.AlphaSearch(c)
						}
						if unknown {
							want := http.StatusBadGateway
							if i > 0 {
								want = http.StatusConflict
							}
							require.Equal(t, want, rec.Code, rec.Body.String())
							require.Contains(t, rec.Body.String(), "image_outcome_unknown")
						} else if i == attempts-1 {
							require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
							require.JSONEq(t, success, rec.Body.String())
						}
					}
					if unknown {
						require.Equal(t, []int64{1}, upstream.calls)
						return
					}
					require.Equal(t, []int64{1, 2}, upstream.calls)
					t.Logf("endpoint=%s client_retry=%t accounts=%v completed=true", endpoint, clientRetry, upstream.calls)
				})
			}
		}
	}
}

func TestOpenAIRequestFailoverSingleAlphaSearch(t *testing.T) {
	a := newPinnedCodexAccount(1, service.StatusActive, true, false)
	a.Concurrency = 0
	u := &requestFailoverAuxiliaryUpstream{successAccount: 99, successBody: alphaSearchSuccess}
	h := newOpenAIImagesSizeRoutingTestHandler(t, []service.Account{a}, u)
	for i := range 2 {
		c, out, _ := newOpenAIPassthroughKeepaliveContext(t)
		c.Request.URL.Path = "/v1/alpha/search"
		c.Request.Body = io.NopCloser(strings.NewReader(`{"model":"gpt-5.6-sol","commands":{"search_query":[{"q":"news"}]}}`))
		if i == 1 {
			u.successAccount = 1
		}
		h.AlphaSearch(c)
		if i == 0 {
			require.GreaterOrEqual(t, out.Code, 400)
			require.Len(t, u.calls, 1)
		} else {
			require.Equal(t, 200, out.Code, out.Body.String())
		}
	}
	require.Equal(t, []int64{1, 1}, u.calls)
}

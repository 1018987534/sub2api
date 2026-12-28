package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/intelligence"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type platformCostAccountRepo struct {
	service.AccountRepository
	account *service.Account
}

func (r *platformCostAccountRepo) GetByID(context.Context, int64) (*service.Account, error) {
	return r.account, nil
}
func (r *platformCostAccountRepo) ListSchedulableByGroupIDAndPlatform(context.Context, int64, string) ([]service.Account, error) {
	return []service.Account{*r.account}, nil
}
func (r *platformCostAccountRepo) ListSchedulableByGroupID(context.Context, int64) ([]service.Account, error) {
	return []service.Account{*r.account}, nil
}
func (r *platformCostAccountRepo) GetGroups(context.Context, int64) ([]service.Group, error) {
	return []service.Group{*r.account.Groups[0]}, nil
}
func (r *platformCostAccountRepo) UpdateExtra(context.Context, int64, map[string]any) error {
	return nil
}

type platformCostUsers struct {
	service.UserRepository
	user *service.User
}

func (r *platformCostUsers) GetByID(context.Context, int64) (*service.User, error) {
	return r.user, nil
}

type platformCostLogs struct {
	service.UsageLogRepository
	mu   sync.Mutex
	rows []service.UsageLog
}

func (r *platformCostLogs) Create(_ context.Context, row *service.UsageLog) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows = append(r.rows, *row)
	return true, nil
}
func (r *platformCostLogs) snapshot() []service.UsageLog {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]service.UsageLog(nil), r.rows...)
}

type platformCostBilling struct {
	service.UsageBillingRepository
	mu    sync.Mutex
	calls int
}

func (r *platformCostBilling) Apply(context.Context, *service.UsageBillingCommand) (*service.UsageBillingApplyResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	return &service.UsageBillingApplyResult{Applied: true}, nil
}

type platformCostUpstream struct {
	t         *testing.T
	mu        sync.Mutex
	calls     int
	failFirst bool
}

func (u *platformCostUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	require.EqualValues(u.t, 7, accountID)
	require.Equal(u.t, "Bearer supplier-fixture", req.Header.Get("Authorization"))
	require.Empty(u.t, req.Header.Get(service.IntelligenceRequestHeader), "routing receipt must never reach a supplier")
	u.mu.Lock()
	u.calls++
	n := u.calls
	u.mu.Unlock()
	if u.failFirst && n == 1 {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"type":"server_error","message":"temporary fixture overload"}}`))}, nil
	}
	payload := `data: {"type":"response.completed","response":{"id":"fixture-response","model":"gpt-6.3-astra","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"21"}]}],"usage":{"input_tokens":100,"output_tokens":20}}}` + "\n\n"
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {fmt.Sprintf("supplier-%d", n)}}, Body: io.NopCloser(strings.NewReader(payload))}, nil
}
func (u *platformCostUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

type platformCostScorer struct{}

func (platformCostScorer) BuiltAt() string { return "fixture" }
func (platformCostScorer) Analyze(out []lmfpd.Output, _ bool) (*lmfpd.Analysis, error) {
	return &lmfpd.Analysis{Decision: "unscorable", Diagnostics: make([]lmfpd.Diagnostic, len(out))}, nil
}

func TestIntelligencePlatformNormalHandlersRecordEveryConfiguredAdminKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, protocol := range []string{"responses", "chat_completions", "messages"} {
		for _, detector := range []string{intelligence.DetectorDubias, intelligence.DetectorCandy} {
			t.Run(protocol+"/"+detector, func(t *testing.T) {
				mr := miniredis.RunT(t)
				rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
				t.Cleanup(func() { _ = rdb.Close() })
				cache := repository.NewGatewayCache(rdb)
				cfg := &config.Config{}
				cfg.Default.RateMultiplier = 1
				group := &service.Group{ID: 79, Name: "不降智-fixture", Platform: service.PlatformOpenAI, Status: service.StatusActive, Hydrated: true, RateMultiplier: .4, AllowMessagesDispatch: true}
				accountRate := .2
				account := &service.Account{ID: 7, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{79}, Groups: []*service.Group{group}, RateMultiplier: &accountRate, Credentials: map[string]any{"api_key": "supplier-fixture", "base_url": "https://supplier.invalid"}, Extra: map[string]any{"use_responses_api": true}}
				user := &service.User{ID: 1, Role: service.RoleAdmin, Status: service.StatusActive, Balance: 100, Concurrency: 5}
				users := &platformCostUsers{user: user}
				logs := &platformCostLogs{}
				billing := &platformCostBilling{}
				upstream := &platformCostUpstream{t: t, failFirst: true}
				billingCache := service.NewBillingCacheService(nil, users, nil, nil, nil, nil, cfg, nil)
				t.Cleanup(billingCache.Stop)
				slots := service.NewConcurrencyService(&concurrencyCacheMock{
					acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
					acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
				})
				gateway := service.NewOpenAIGatewayService(&platformCostAccountRepo{account: account}, logs, billing, users, nil, nil, cache, cfg, nil, slots, service.NewBillingService(cfg, nil), nil, billingCache, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
				t.Cleanup(gateway.StopOpenAICodexTicketHarvester)
				h := NewOpenAIGatewayHandler(gateway, slots, billingCache, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
				keys := map[string]*service.APIKey{}
				for _, id := range []int64{1381, 1384} {
					secret := fmt.Sprintf("platform-fixture-%d", id)
					keys[secret] = &service.APIKey{ID: id, UserID: 1, User: user, GroupID: &group.ID, Group: group, Status: service.StatusActive, Key: secret}
				}
				router := gin.New()
				// Match the deployed edge's trust boundary before normal API auth.
				router.Use(func(c *gin.Context) {
					for name := range c.Request.Header {
						if strings.HasPrefix(strings.ToLower(name), "x-sub2api-") {
							c.Request.Header.Del(name)
						}
					}
					c.Next()
				})
				router.Use(middleware.ClientRequestID())
				router.Use(func(c *gin.Context) {
					key := keys[strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")]
					if key == nil {
						c.AbortWithStatus(401)
						return
					}
					c.Set(string(middleware.ContextKeyAPIKey), key)
					c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.UserID, Concurrency: 5})
					c.Set(string(middleware.ContextKeyUserRole), key.User.Role)
					c.Next()
				})
				router.POST("/v1/responses", h.Responses)
				router.POST("/v1/chat/completions", h.ChatCompletions)
				router.POST("/v1/messages", h.Messages)
				server := httptest.NewServer(router)
				t.Cleanup(server.Close)
				sampleCount := 3
				if detector == intelligence.DetectorCandy {
					sampleCount = 1
				}
				ids := map[string]bool{}
				for _, keyID := range []int64{1381, 1384} {
					c := intelligence.DefaultConfig(79)
					c.Detector = detector
					c.Model, c.Protocol, c.APIKeyID, c.UpdatedBy = "gpt-6.3-astra", protocol, keyID, 1
					probe := &intelligence.HTTPProbe{Endpoint: server.URL, Resolve: func(_ context.Context, config intelligence.Config) (string, error) {
						for secret, key := range keys {
							if key.ID == config.APIKeyID {
								return secret, nil
							}
						}
						return "", errors.New("unknown configured key")
					}, LoadDubias: func(context.Context) (intelligence.DubiasScorer, error) { return platformCostScorer{}, nil }}
					result := gateway.RunIntelligenceCheck(service.WithIntelligencePlatformRequests(context.Background(), c, probe, ""), c, group)
					samples := []intelligence.DubiasSample{}
					if detector == intelligence.DetectorCandy {
						require.NotNil(t, result.Candy, "%+v", result)
						require.Nil(t, result.Fingerprint)
						samples = append(samples, result.Candy.Sample)
					} else {
						require.NotNil(t, result.Fingerprint, "%+v", result)
						samples = result.Fingerprint.Samples
					}
					require.Len(t, samples, sampleCount)
					if keyID == 1381 {
						require.Len(t, samples[0].Retries, 1)
						require.Equal(t, 503, samples[0].Retries[0].HTTPStatus)
					}
					for _, sample := range samples {
						require.Empty(t, sample.ErrorCode, "%+v", sample)
						require.EqualValues(t, 7, sample.AccountID)
						require.True(t, strings.HasPrefix(sample.RequestID, "client:"), sample.RequestID)
						require.False(t, ids[sample.RequestID], "every sample is separately billed")
						ids[sample.RequestID] = true
					}
				}
				recoveryCalls := 0
				if protocol == "responses" {
					generation := time.Now().Add(-time.Minute).Format(time.RFC3339Nano)
					account.Extra["intelligence_pause_until"] = generation
					account.Extra["intelligence_recovery_required"] = true
					c := intelligence.DefaultConfig(79)
					c.Detector = detector
					c.Model, c.Protocol, c.APIKeyID, c.UpdatedBy = "gpt-6.3-astra", protocol, 1381, 1
					probe := &intelligence.HTTPProbe{Endpoint: server.URL, Resolve: func(_ context.Context, config intelligence.Config) (string, error) {
						for secret, key := range keys {
							if key.ID == config.APIKeyID {
								return secret, nil
							}
						}
						return "", errors.New("unknown configured key")
					}, LoadDubias: func(context.Context) (intelligence.DubiasScorer, error) { return platformCostScorer{}, nil }}
					claim := &intelligence.RecoveryClaim{AccountID: account.ID, Generation: generation, Config: c}
					result := gateway.RunIntelligenceRecovery(service.WithIntelligencePlatformRequests(context.Background(), c, probe, generation), claim)
					require.EqualValues(t, account.ID, result.AccountID)
					require.Empty(t, result.Answer, "recovery history stays status-only")
					recoveryCalls = sampleCount
				}
				rows := logs.snapshot()
				require.Len(t, rows, 2*sampleCount+recoveryCalls)
				totals := map[int64]float64{}
				for _, row := range rows[:2*sampleCount] {
					require.EqualValues(t, 1, row.UserID)
					require.True(t, ids[row.RequestID], row.RequestID)
					require.Equal(t, 100, row.InputTokens)
					require.Equal(t, 20, row.OutputTokens)
					require.Positive(t, row.ActualCost)
					base := row.TotalCost
					if row.AccountStatsCost != nil {
						base = *row.AccountStatsCost
					}
					require.NotNil(t, row.AccountRateMultiplier)
					totals[row.APIKeyID] += base * *row.AccountRateMultiplier
				}
				require.Positive(t, totals[1381])
				require.InDelta(t, totals[1381], totals[1384], 1e-12)
				if recoveryCalls > 0 {
					for _, row := range rows[2*sampleCount:] {
						require.EqualValues(t, 1, row.UserID)
						require.EqualValues(t, 1381, row.APIKeyID)
						require.EqualValues(t, 7, row.AccountID)
						require.Positive(t, row.ActualCost)
					}
				}
				billing.mu.Lock()
				calls := billing.calls
				billing.mu.Unlock()
				require.Equal(t, 2*sampleCount+recoveryCalls, calls, "each normal sample, including recovery, is billed once")
			})
		}
	}
}

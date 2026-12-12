//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

func TestNonGPTGatewaySelectionUsesOfficialScoreAcrossPaths(t *testing.T) {
	for _, platform := range []string{PlatformAnthropic, PlatformGemini, PlatformAntigravity} {
		for _, mode := range []string{"legacy", "load", "routed", "load_error", "full", "acquire_race", "excluded", "disabled"} {
			t.Run(platform+"/"+mode, func(t *testing.T) {
				group := &Group{ID: 1, Platform: platform, Status: StatusActive, Hydrated: true}
				model := "claude-sonnet-4-5"
				if platform == PlatformGemini {
					model = "gemini-2.5-pro"
				}
				accounts := []Account{
					{ID: 1, Platform: platform, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 5, RateMultiplier: floatPtr(1), GroupIDs: []int64{1}},
					{ID: 2, Platform: platform, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 5, RateMultiplier: floatPtr(0.1), GroupIDs: []int64{1}},
				}
				repo := &mockAccountRepoForPlatform{accounts: accounts, accountsByID: map[int64]*Account{}}
				for i := range repo.accounts {
					repo.accountsByID[repo.accounts[i].ID] = &repo.accounts[i]
				}
				cache := &mockConcurrencyCache{}
				cfg := testConfig()
				cfg.Gateway.Scheduling.LoadBatchEnabled = mode != "legacy"
				var excluded map[int64]struct{}
				want := int64(2)
				switch mode {
				case "routed":
					group.ModelRoutingEnabled = true
					group.ModelRouting = map[string][]int64{model: {1, 2}}
				case "load_error":
					cache.loadBatchErr = errors.New("unavailable")
				case "full":
					cache.loadMap = map[int64]*AccountLoadInfo{1: {AccountID: 1, LoadRate: 100}, 2: {AccountID: 2, LoadRate: 100}}
				case "acquire_race":
					cache.acquireResults = map[int64]bool{2: false}
					want = 1
				case "excluded":
					excluded = map[int64]struct{}{2: {}}
					want = 1
				case "disabled":
					repo.accounts[1].Schedulable = false
					want = 1
				}
				svc := &GatewayService{accountRepo: repo, groupRepo: &mockGroupRepoForGateway{groups: map[int64]*Group{1: group}}, cache: &mockGatewayCacheForPlatform{}, cfg: cfg, concurrencyService: NewConcurrencyService(cache), rateLimitService: &RateLimitService{}}
				ctx := context.WithValue(context.Background(), ctxkey.Group, group)
				result, err := svc.SelectAccountWithLoadAwareness(ctx, &group.ID, "", model, excluded, "", 0)
				require.NoError(t, err)
				require.Equal(t, want, result.Account.ID)
				if mode == "full" {
					require.NotNil(t, result.WaitPlan)
				}
				if result.ReleaseFunc != nil {
					result.ReleaseFunc()
				}
			})
		}
	}
}

type nonGPTDelayedStream struct {
	io.Reader
	once sync.Once
}

func (r *nonGPTDelayedStream) Read(p []byte) (int, error) {
	r.once.Do(func() { time.Sleep(5 * time.Millisecond) })
	return r.Reader.Read(p)
}

func TestNonGPTGeminiPublicForwardersCollectRealTTFTAndFailures(t *testing.T) {
	for _, protocol := range []string{"native", "messages", "chat", "responses"} {
		for _, success := range []bool{true, false} {
			name := protocol + "/success"
			payload := geminiSignalTestStopSSE
			if !success {
				name = protocol + "/failure"
				payload = "data: {\"error\":{\"code\":503,\"message\":\"service unavailable\",\"status\":\"UNAVAILABLE\"}}\n\n"
			}
			t.Run(name, func(t *testing.T) {
				svc := newGeminiSignalService("text/event-stream", payload)
				upstream := svc.httpUpstream.(*geminiCompatHTTPUpstreamStub)
				upstream.response.Body = io.NopCloser(&nonGPTDelayedStream{Reader: strings.NewReader(payload)})
				c, _ := newGeminiNativeTestContext(t)
				account := geminiPoolModeAPIKeyAccount()
				c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.AccountID, account.ID))
				var result *ForwardResult
				var err error
				switch protocol {
				case "native":
					result, err = svc.ForwardNative(context.Background(), c, account, "gemini-2.5-flash", "streamGenerateContent", true, geminiSignalTestRequest())
				case "messages":
					result, err = svc.Forward(context.Background(), c, account, []byte(`{"model":"gemini-2.5-flash","stream":true,"max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`))
				case "chat":
					result, err = svc.ForwardAsChatCompletions(context.Background(), c, account, []byte(`{"model":"gemini-2.5-flash","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
				case "responses":
					result, err = svc.ForwardAsResponses(context.Background(), c, account, []byte(`{"model":"gemini-2.5-flash","stream":true,"store":false,"input":"hi"}`))
				}
				rate, ttft, sampled := svc.rateLimitService.nonGPTAccountRuntimeStats().snapshot(account.ID)
				if success {
					require.NoError(t, err)
					require.NotNil(t, result)
					require.True(t, sampled)
					require.GreaterOrEqual(t, ttft, 5.0)
					require.Zero(t, rate)
				} else {
					require.Error(t, err)
					require.False(t, sampled)
					require.InDelta(t, 0.2, rate, 0.00001)
				}
			})
		}
	}
}

package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/intelligence"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type intelligenceReceiptCache struct {
	stubGatewayCache
	mu   sync.Mutex
	data map[string][]byte
}

func (c *intelligenceReceiptCache) PutIntelligenceRequest(_ context.Context, token string, raw []byte, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.data == nil {
		c.data = make(map[string][]byte)
	}
	c.data[token] = append([]byte(nil), raw...)
	return nil
}

func (c *intelligenceReceiptCache) TakeIntelligenceRequest(_ context.Context, token string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	raw, ok := c.data[token]
	delete(c.data, token)
	if !ok {
		return nil, errors.New("receipt missing")
	}
	return raw, nil
}

func TestIntelligencePlatformReceiptIsScopedAndSingleUse(t *testing.T) {
	for _, change := range []string{"valid", "key", "owner", "user", "group", "body", "path", "expired", "disabled", "isolated", "recovery", "superseded", "recovery_not_due", "profit"} {
		t.Run(change, func(t *testing.T) {
			group := &Group{ID: 79, Name: "不降智-fixture", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
			user := &User{ID: 1, Role: RoleAdmin}
			key := &APIKey{ID: 1381, UserID: 1, User: user, GroupID: &group.ID, Group: group}
			account := Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, GroupIDs: []int64{79}, Extra: map[string]any{"use_responses_api": true}}
			body := []byte(`{"model":"gpt-6.3-astra","input":"challenge"}`)
			r := intelligencePlatformReceipt{KeyID: key.ID, UserID: 1, GroupID: group.ID, AccountID: account.ID, Model: "gpt-6.3-astra", Protocol: "responses", Path: "/v1/responses", BodyHash: intelligenceBodyHash(body), ExpiresAt: time.Now().Add(time.Minute)}
			switch change {
			case "key":
				key.ID++
			case "owner":
				key.UserID++
			case "user":
				user.Role = RoleUser
			case "group":
				other := int64(5)
				key.GroupID = &other
			case "body":
				body = []byte(`{"model":"gpt-6.3-astra","input":"different"}`)
			case "path":
				r.Path = "/v1/messages"
			case "expired":
				r.ExpiresAt = time.Now().Add(-time.Second)
			case "disabled":
				account.Schedulable = false
			case "profit":
				group.ProfitControlEnabled = true
				group.ProfitMinMargin = .9
			case "isolated", "recovery", "superseded", "recovery_not_due":
				generation := time.Now().Add(-time.Minute).Format(time.RFC3339Nano)
				if change == "recovery_not_due" {
					generation = time.Now().Add(time.Minute).Format(time.RFC3339Nano)
				}
				account.Extra[intelligencePauseUntilKey], account.Extra[intelligenceRecoveryRequiredKey] = generation, true
				if change != "isolated" {
					r.Generation = generation
				}
				if change == "superseded" {
					r.Generation = "old"
				}
			}
			cache := &intelligenceReceiptCache{}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, cache: cache, accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{account}}}
			token := uuid.NewString()
			raw, err := json.Marshal(r)
			require.NoError(t, err)
			require.NoError(t, cache.PutIntelligenceRequest(context.Background(), token, raw, time.Minute))
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(body)))
			req.Header.Set(IntelligenceRequestHeader, token)
			ctx, err := svc.BindIntelligencePlatformRequest(req.Context(), req, key, body)
			if change != "valid" && change != "recovery" {
				require.Error(t, err)
				require.False(t, IsIntelligencePlatformRequest(ctx))
				return
			}
			require.NoError(t, err)
			require.True(t, IsIntelligencePlatformRequest(ctx))
			require.Empty(t, req.Header.Get(IntelligenceRequestHeader))
			selected, bound, err := intelligencePlatformSelection(ctx, &group.ID, nil)
			require.NoError(t, err)
			require.True(t, bound)
			require.EqualValues(t, 7, selected.Account.ID)
			require.True(t, selected.Acquired)
			require.False(t, selected.ProfitGateActive(), "the request already has a protected profit gate; probe sessions do not need sticky bindings")
			require.Nil(t, selected.ReleaseFunc, "the original round owns the only slot")
			_, _, err = intelligencePlatformSelection(ctx, &group.ID, map[int64]struct{}{7: {}})
			require.Error(t, err, "a failed pinned account must not switch")
			req.Header.Set(IntelligenceRequestHeader, token)
			_, err = svc.BindIntelligencePlatformRequest(context.Background(), req, key, body)
			require.Error(t, err, "a receipt must be consumed only once")
		})
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	ctx, err := (&OpenAIGatewayService{}).BindIntelligencePlatformRequest(req.Context(), req, nil, nil)
	require.NoError(t, err)
	require.False(t, IsIntelligencePlatformRequest(ctx), "ordinary requests retain their normal path")
}

func TestIntelligencePlatformTransportUsesConfiguredKeyAndBilledRequestID(t *testing.T) {
	cache := &intelligenceReceiptCache{}
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests++
		require.Equal(t, "Bearer configured-platform-key", req.Header.Get("Authorization"))
		require.NotEmpty(t, req.Header.Get(IntelligenceRequestHeader))
		token := req.Header.Get(IntelligenceRequestHeader)
		_, err := cache.TakeIntelligenceRequest(req.Context(), token)
		require.NoError(t, err)
		require.NoError(t, cache.PutIntelligenceRequest(req.Context(), token+":outcome", []byte(`{}`), time.Minute))
		w.Header().Set("X-Client-Request-ID", "fixture-client-id")
		w.Header().Set("Content-Type", "text/event-stream")
		progress := `data: {"type":"response.in_progress","padding":"` + strings.Repeat("a", 4096) + "\"}\n\n"
		_, _ = io.WriteString(w, strings.Repeat(progress, 513))
		_, _ = io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"21"}]}]}}`+"\n\n")
	}))
	defer server.Close()
	c := intelligence.DefaultConfig(79)
	c.APIKeyID, c.UpdatedBy = 1381, 1
	probe := &intelligence.HTTPProbe{Endpoint: server.URL, Resolve: func(context.Context, intelligence.Config) (string, error) { return "configured-platform-key", nil }}
	svc := &OpenAIGatewayService{cache: cache}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	writer := &intelligenceRecoveryWriter{header: make(http.Header), cancel: cancel}
	path, body, err := intelligence.ProbeRequest(c)
	require.NoError(t, err)
	result, err := svc.forwardIntelligencePlatformAttempt(ctx, writer, &Account{ID: 7}, &intelligencePlatform{config: c, probe: probe}, path, body)
	require.NoError(t, err)
	require.Equal(t, 1, requests)
	require.Empty(t, result.RequestID)
	require.Equal(t, "client:fixture-client-id", writer.probe.requestID)
	require.Equal(t, 200, writer.status)
	require.Nil(t, writer.platformFailure)
	answer, err := writer.stream.Answer()
	require.NoError(t, err)
	require.Equal(t, "21", answer, "progress events do not consume the bounded answer budget")
	require.Empty(t, cache.data, "routing receipts are cleaned after the HTTP call")
}

func TestIntelligencePlatformAdmissionFailureDoesNotDegradeAccount(t *testing.T) {
	cache := &intelligenceReceiptCache{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"code":"API_KEY_RATE_5H_EXCEEDED"}}`))
	}))
	defer server.Close()
	c := intelligence.DefaultConfig(79)
	c.APIKeyID, c.UpdatedBy = 1381, 1
	probe := &intelligence.HTTPProbe{Endpoint: server.URL, Resolve: func(context.Context, intelligence.Config) (string, error) { return "configured-platform-key", nil }}
	svc := &OpenAIGatewayService{cache: cache}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	writer := &intelligenceRecoveryWriter{header: make(http.Header), cancel: cancel}
	path, body, err := intelligence.ProbeRequest(c)
	require.NoError(t, err)
	_, err = svc.forwardIntelligencePlatformAttempt(ctx, writer, &Account{ID: 7}, &intelligencePlatform{config: c, probe: probe}, path, body)
	require.NoError(t, err)
	decision := writer.attemptFailure(nil, nil)
	require.NotNil(t, decision)
	require.Equal(t, "fixed_account_admission_rejected", decision.code)
	require.False(t, failedIntelligenceSample(intelligence.Record{
		Status:      "error",
		Fingerprint: &intelligence.DubiasResult{Reason: "sample_failed", Samples: []intelligence.DubiasSample{{AccountID: 7, ErrorCode: decision.code}}},
	}, 7), "Key/account admission errors are not evidence of model degradation")
}

func TestIntelligencePlatformUnconfirmedAnswerCannotAffectAccount(t *testing.T) {
	cache := &intelligenceReceiptCache{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"21"}]}]}`)
	}))
	defer server.Close()
	c := intelligence.DefaultConfig(79)
	c.APIKeyID, c.UpdatedBy = 1381, 1
	probe := &intelligence.HTTPProbe{Endpoint: server.URL, Resolve: func(context.Context, intelligence.Config) (string, error) { return "configured-platform-key", nil }}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	writer := &intelligenceRecoveryWriter{header: make(http.Header), cancel: cancel}
	path, body, err := intelligence.ProbeRequest(c)
	require.NoError(t, err)
	_, err = (&OpenAIGatewayService{cache: cache}).forwardIntelligencePlatformAttempt(ctx, writer, &Account{ID: 7}, &intelligencePlatform{config: c, probe: probe}, path, body)
	require.NoError(t, err)
	require.NotNil(t, writer.platformFailure)
	require.Equal(t, "platform_unconfirmed", writer.platformFailure.stop)
	require.Equal(t, "fixed_account_admission_rejected", writer.platformFailure.code)
}

func TestIntelligencePlatformUnconfirmedRoundStaysError(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"21"}]}]}`)
			}))
			defer server.Close()
			c := intelligence.DefaultConfig(79)
			c.APIKeyID, c.UpdatedBy = 1381, 1
			probe := &intelligence.HTTPProbe{Endpoint: server.URL, Resolve: func(context.Context, intelligence.Config) (string, error) { return "configured-platform-key", nil }}
			ctx, cancel := context.WithTimeout(WithIntelligencePlatformRequests(context.Background(), c, probe, ""), time.Minute)
			defer cancel()
			svc := &OpenAIGatewayService{cache: &intelligenceReceiptCache{}}
			result := svc.runIntelligenceFixedAccount(ctx, cancel, &Account{ID: 7}, c, func(context.Context) (intelligence.DubiasScorer, error) {
				return fixedFingerprintScorer{"normal"}, nil
			}, &intelligence.DubiasSelection{Source: "scheduler"})
			require.Equal(t, 1, calls, "unconfirmed calls must not repeat billed requests")
			require.Equal(t, "error", result.Status)
			require.Len(t, result.Fingerprint.Samples, 1)
			require.Equal(t, "fixed_account_admission_rejected", result.Fingerprint.Samples[0].ErrorCode)
			require.Equal(t, "platform_unconfirmed", result.Fingerprint.Samples[0].StopReason)
			require.False(t, failedIntelligenceSample(result, 7), "serialized diagnostics must not punish the account")
		})
	}
}

func TestIntelligencePlatformIsRequiredForProductionRunners(t *testing.T) {
	c := intelligence.DefaultConfig(79)
	svc := &OpenAIGatewayService{}
	check := svc.RunIntelligenceCheck(context.Background(), c, &Group{ID: 79})
	require.Equal(t, "error", check.Status)
	require.Equal(t, "fixed_account_configuration_unavailable", check.Error)
	recovery := svc.RunIntelligenceRecovery(context.Background(), &intelligence.RecoveryClaim{AccountID: 7, Config: c})
	require.Equal(t, "error", recovery.Status)
	require.Equal(t, "fixed_account_configuration_unavailable", recovery.Error)
	// No account repository or forwarder was installed: neither runner tried
	// to select or contact a supplier without a configured platform key.
}

func TestIntelligencePlatformMissingKeyDoesNotDegradeSelectedAccount(t *testing.T) {
	c := intelligence.DefaultConfig(79)
	c.APIKeyID, c.UpdatedBy = 1381, 1
	probe := &intelligence.HTTPProbe{Endpoint: "http://127.0.0.1:1", Resolve: func(context.Context, intelligence.Config) (string, error) {
		return "", errors.New("configured key disabled")
	}}
	ctx, cancel := context.WithTimeout(WithIntelligencePlatformRequests(context.Background(), c, probe, ""), time.Minute)
	defer cancel()
	svc := &OpenAIGatewayService{cache: &intelligenceReceiptCache{}}
	result := svc.runIntelligenceFixedAccount(ctx, cancel, &Account{ID: 7}, c, func(context.Context) (intelligence.DubiasScorer, error) {
		return fixedFingerprintScorer{"normal"}, nil
	}, &intelligence.DubiasSelection{Source: "scheduler"})
	require.Equal(t, "error", result.Status)
	require.Len(t, result.Fingerprint.Samples, 1)
	require.Equal(t, "credential_unavailable", result.Fingerprint.Samples[0].ErrorCode)
	require.False(t, failedIntelligenceSample(result, 7))
}

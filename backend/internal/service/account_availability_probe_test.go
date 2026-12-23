//go:build unit

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

type availabilityProbeFixtureRepo struct {
	AccountRepository
	account *Account
	writes  atomic.Int64
}

func (r *availabilityProbeFixtureRepo) GetByID(context.Context, int64) (*Account, error) {
	return r.account, nil
}
func (r *availabilityProbeFixtureRepo) SetError(context.Context, int64, string) error {
	r.writes.Add(1)
	return nil
}
func (r *availabilityProbeFixtureRepo) ClearError(context.Context, int64) error {
	r.writes.Add(1)
	return nil
}
func (r *availabilityProbeFixtureRepo) SetRateLimited(context.Context, int64, time.Time) error {
	r.writes.Add(1)
	return nil
}
func (r *availabilityProbeFixtureRepo) ClearRateLimit(context.Context, int64) error {
	r.writes.Add(1)
	return nil
}
func (r *availabilityProbeFixtureRepo) UpdateExtra(context.Context, int64, map[string]any) error {
	r.writes.Add(1)
	return nil
}
func (r *availabilityProbeFixtureRepo) Update(context.Context, *Account) error {
	r.writes.Add(1)
	return nil
}

type availabilityProbeHTTP struct{ client *http.Client }

func (u *availabilityProbeHTTP) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.client.Do(req)
}
func (u *availabilityProbeHTTP) DoWithTLS(req *http.Request, p string, id int64, n int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, p, id, n)
}

func TestGroupAutoDisableRealHTTPProbe(t *testing.T) {
	for _, tc := range []struct {
		name   string
		code   int
		body   string
		status string
	}{
		{"real text", 200, "data: {\"choices\":[{\"delta\":{\"content\":\"OK\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", "success"},
		{"upstream unavailable", 503, "upstream unavailable", "failed"},
		{"empty HTTP 200", 200, "data: [DONE]\n\n", "failed"},
		{"partial content without completion", 200, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n", "failed"},
		{"unauthorized no account mutation", 401, "unauthorized", "failed"},
		{"rate limited no account recovery", 429, "{\"error\":{\"message\":\"limited\"}}", "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				require.Equal(t, "POST", r.Method)
				require.Equal(t, "/v1/chat/completions", r.URL.Path)
				var body map[string]any
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				require.Equal(t, "deepseek-chat", body["model"])
				require.Contains(t, body["messages"].([]any)[0].(map[string]any)["content"], "Reply only OK.")
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("x-ratelimit-reset-requests", "1h")
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			a := &Account{ID: 77, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Status: StatusError, Credentials: map[string]any{"api_key": "fixture", "base_url": server.URL + "/v1", "api_protocol": APIProtocolAdaptive}}
			repo := &availabilityProbeFixtureRepo{account: a}
			svc := NewAccountTestService(repo, nil, nil, nil, nil, &availabilityProbeHTTP{server.Client()}, rawChatCompletionsTestConfig(), nil)
			result, err := svc.RunAvailabilityProbe(context.Background(), a.ID, "deepseek-chat")
			require.NoError(t, err)
			require.Equal(t, tc.status, result.Status)
			require.EqualValues(t, 1, calls.Load(), "adaptive availability uses one text endpoint, not a full multi-protocol audit")
			require.Zero(t, repo.writes.Load())
			require.Equal(t, StatusError, a.Status)
			require.Equal(t, APIProtocolAdaptive, a.Credentials["api_protocol"])
		})
	}
}
func TestGroupAutoDisableProbeSetupFailureInconclusive(t *testing.T) {
	repo := &availabilityProbeFixtureRepo{account: &Account{ID: 77, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Credentials: map[string]any{}}}
	svc := NewAccountTestService(repo, nil, nil, nil, nil, &availabilityProbeHTTP{http.DefaultClient}, rawChatCompletionsTestConfig(), nil)
	result, err := svc.RunAvailabilityProbe(context.Background(), 77, "deepseek-chat")
	require.ErrorContains(t, err, "did not reach an upstream")
	require.Nil(t, result)
	require.Zero(t, repo.writes.Load())
}
func TestGroupAutoDisableProbeHonorsCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body); <-r.Context().Done() }))
	defer server.Close()
	repo := &availabilityProbeFixtureRepo{account: &Account{ID: 77, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture", "base_url": server.URL, "api_protocol": APIProtocolChatCompletions}}}
	svc := NewAccountTestService(repo, nil, nil, nil, nil, &availabilityProbeHTTP{server.Client()}, rawChatCompletionsTestConfig(), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	result, err := svc.RunAvailabilityProbe(ctx, 77, "deepseek-chat")
	require.NoError(t, err)
	require.Equal(t, "failed", result.Status)
	require.True(t, strings.Contains(result.ErrorMessage, "deadline exceeded"))
	require.Zero(t, repo.writes.Load())
}

func TestGroupAutoDisableUsesSavedDirectoryForTextModel(t *testing.T) {
	var gets, posts atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			gets.Add(1)
			require.Equal(t, "/v1/models", r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "{\"data\":[{\"id\":\"deepseek-v4.1-flash\"}]}")
			return
		}
		posts.Add(1)
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Equal(t, "deepseek-v4.1-flash", body["model"])
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"OK\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	a := &Account{ID: 88, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"api_key": "fixture", "base_url": server.URL + "/v1", "api_protocol": APIProtocolChatCompletions}, Extra: map[string]any{UpstreamModelSyncEnabledKey: true}}
	repo := &availabilityProbeFixtureRepo{account: a}
	svc := NewAccountTestService(repo, nil, nil, nil, nil, &availabilityProbeHTTP{server.Client()}, rawChatCompletionsTestConfig(), nil)
	p := &groupAutoDisableAccountProber{tests: svc}
	ok, err := p.ProbeGroupAccount(context.Background(), &Group{Platform: PlatformDeepseek}, a)
	require.Error(t, err)
	require.False(t, ok)
	require.Zero(t, posts.Load())
	seedScheduledModels(a, "deepseek-search", "deepseek-v4.1-flash")
	ok, err = p.ProbeGroupAccount(context.Background(), &Group{Platform: PlatformDeepseek}, a)
	require.NoError(t, err)
	require.True(t, ok)
	require.Zero(t, gets.Load())
	require.EqualValues(t, 1, posts.Load())
	require.Zero(t, repo.writes.Load())
	require.Nil(t, a.Credentials["model_mapping"])
}

func TestGroupAutoDisableUpstreamDeadlineCountsAsFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body); <-r.Context().Done() }))
	defer server.Close()
	a := &Account{ID: 89, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture", "base_url": server.URL, "api_protocol": APIProtocolChatCompletions}}
	repo := &availabilityProbeFixtureRepo{account: a}
	svc := NewAccountTestService(repo, nil, nil, nil, nil, &availabilityProbeHTTP{server.Client()}, rawChatCompletionsTestConfig(), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	ok, err := (&groupAutoDisableAccountProber{tests: svc}).ProbeGroupAccount(ctx, &Group{DefaultMappedModel: "deepseek-flash"}, a)
	require.NoError(t, err, "an attempted upstream deadline must count toward consecutive failures")
	require.False(t, ok)
	require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
}

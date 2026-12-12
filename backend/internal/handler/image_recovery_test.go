//go:build unit

package handler

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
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

const recoveryResult = `{"created":123,"data":[{"b64_json":"aW1hZ2U="}]}`

type recoveryUpstream struct {
	service.HTTPUpstream
	calls            atomic.Int64
	status           int
	body             string
	firstSuccess     bool
	started, release chan struct{}
}

func (u *recoveryUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	call := u.calls.Add(1)
	if call == 1 && u.firstSuccess {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(recoveryResult))}, nil
	}
	if call == 1 && u.started != nil {
		close(u.started)
		select {
		case <-u.release:
		case <-time.After(4 * time.Second):
			return nil, errors.New("fixture blocked")
		}
	}
	if u.status == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	return &http.Response{StatusCode: u.status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(u.body))}, nil
}

func recoveryHandler(t *testing.T, u *recoveryUpstream) (*OpenAIGatewayHandler, chan *service.UsageLog) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	accounts := []service.Account{newPinnedCodexAccount(1, service.StatusActive, true, false), newPinnedCodexAccount(2, service.StatusActive, true, false)}
	for i := range accounts {
		accounts[i].Concurrency = 0
	}
	repo := openAIImagesFailoverAccountRepo{accounts: accounts}
	usage := make(chan *service.UsageLog, 10)
	logs := &openAIWSUsageHandlerUsageLogRepoStub{created: usage}
	g := service.NewOpenAIGatewayService(repo, logs, nil, nil, nil, nil, nil, cfg, nil, nil, service.NewBillingService(cfg, nil), nil, nil, u, service.NewDeferredService(repo, nil, time.Minute), nil, nil, nil, nil, nil, nil, nil)
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	h := NewOpenAIGatewayHandler(g, service.NewConcurrencyService(nil), billing, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
	h.maxAccountSwitches = 5
	return h, usage
}

func recoveryRequest(t *testing.T, ctx context.Context, red uint8, fields ...string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	require.NoError(t, w.WriteField("model", "gpt-image-2"))
	require.NoError(t, w.WriteField("prompt", "synthetic fixture"))
	for i := 0; i < len(fields); i += 2 {
		require.NoError(t, w.WriteField(fields[i], fields[i+1]))
	}
	f, err := w.CreateFormFile("image", "input.png")
	require.NoError(t, err)
	im := image.NewRGBA(image.Rect(0, 0, 1, 1))
	im.Set(0, 0, color.RGBA{R: red, A: 255})
	require.NoError(t, png.Encode(f, im))
	require.NoError(t, w.Close())
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/edits", &buf).WithContext(ctx)
	c.Request.Header.Set("Content-Type", w.FormDataContentType())
	group := &service.Group{ID: 42, Platform: service.PlatformOpenAI, AllowImageGeneration: true}
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 99, UserID: 100, GroupID: &group.ID, Group: group, User: &service.User{ID: 100}})
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 100})
	return c, rec
}

func TestImageRecoveryConnectedTimeoutAndParameters(t *testing.T) {
	u := &recoveryUpstream{status: 504, body: `{"error":{"message":"timeout"}}`}
	h, usage := recoveryHandler(t, u)
	for i, seed := range []string{"1", "1", "2"} {
		c, rec := recoveryRequest(t, context.Background(), 0, "seed", seed)
		c.Request.Header.Set("Idempotency-Key", "same-paid-operation")
		h.Images(c)
		require.Equal(t, 504, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "image_upstream_timeout")
		require.EqualValues(t, []int{1, 1, 2}[i], u.calls.Load())
	}
	require.Empty(t, usage)
}

func TestImageRecoveryExhaustedAccounts(t *testing.T) {
	u := &recoveryUpstream{status: 500, body: `{"error":{"message":"failed"}}`}
	h, usage := recoveryHandler(t, u)
	for i := range 4 {
		c, rec := recoveryRequest(t, context.Background(), 0)
		h.Images(c)
		require.Equal(t, 502, rec.Code, rec.Body.String())
		require.EqualValues(t, 2+i, u.calls.Load(), "first request tries each account once, fresh retries get one eligible route")
	}
	require.Empty(t, usage)
}

func TestImageRecoveryPartialBatchDoesNotResubmitSuccess(t *testing.T) {
	for _, code := range []int{500, 504, 0} {
		u := &recoveryUpstream{firstSuccess: true, status: code, body: `{"error":{"message":"failed"}}`}
		h, usage := recoveryHandler(t, u)
		for i := range 2 {
			c, rec := recoveryRequest(t, context.Background(), 0, "n", "3")
			h.Images(c)
			require.Equal(t, 200, rec.Code, rec.Body.String())
			require.Equal(t, "aW1hZ2U=", gjson.GetBytes(rec.Body.Bytes(), "data.0.b64_json").String())
			require.EqualValues(t, 3, gjson.GetBytes(rec.Body.Bytes(), "requested_count").Int())
			require.EqualValues(t, 1, gjson.GetBytes(rec.Body.Bytes(), "completed_count").Int())
			require.Equal(t, "image_partial_result", gjson.GetBytes(rec.Body.Bytes(), "partial_error.code").String())
			if i == 1 {
				require.Equal(t, "true", rec.Header().Get("X-Image-Replayed"))
			}
		}
		require.EqualValues(t, 2, u.calls.Load())
		require.Len(t, usage, 1)
		require.EqualValues(t, 1, (<-usage).ImageCount)
	}
}

func TestImageRecoveryDisconnectDuringGeneration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		replay int
		code   string
	}{
		{"success", 200, recoveryResult, 200, ""},
		{"timeout", 504, `{"error":{"message":"gateway timeout"}}`, 504, "image_upstream_timeout"},
		{"unknown", 0, "", 409, "image_outcome_unknown"},
		{"empty", 200, `{"data":[]}`, 409, "image_outcome_unknown"},
		{"error in 200", 200, `{"error":{"message":"failed"}}`, 409, "image_outcome_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := &recoveryUpstream{status: tc.status, body: tc.body, started: make(chan struct{}), release: make(chan struct{})}
			h, usage := recoveryHandler(t, u)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			first, _ := recoveryRequest(t, ctx, 0)
			first.Request.Header.Set("Idempotency-Key", "same-paid-operation")
			done := make(chan int, 1)
			go func() { h.Images(first); done <- first.Writer.Status() }()
			select {
			case <-u.started:
			case <-time.After(time.Second):
				t.Fatal("upstream not reached")
			}
			cancel()
			dup, d := recoveryRequest(t, context.Background(), 0)
			dup.Request.Header.Set("Idempotency-Key", "same-paid-operation")
			h.Images(dup)
			require.Equal(t, 409, d.Code)
			require.Equal(t, "3", d.Header().Get("Retry-After"))
			require.Contains(t, d.Body.String(), "image_in_progress")
			close(u.release)
			select {
			case status := <-done:
				if tc.code != "" {
					require.Equal(t, 499, status)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("first request stuck")
			}
			for range 2 {
				retry, out := recoveryRequest(t, context.Background(), 0)
				retry.Request.Header.Set("Idempotency-Key", "same-paid-operation")
				h.Images(retry)
				require.Equal(t, tc.replay, out.Code, out.Body.String())
				if tc.code == "" {
					require.JSONEq(t, recoveryResult, out.Body.String())
					require.Equal(t, "true", out.Header().Get("X-Image-Replayed"))
				} else {
					require.Contains(t, out.Body.String(), tc.code)
				}
			}
			require.EqualValues(t, 1, u.calls.Load())
			if tc.code == "" {
				require.Len(t, usage, 1)
			} else {
				require.Empty(t, usage)
			}
			changed, _ := recoveryRequest(t, context.Background(), 255)
			h.Images(changed)
			require.EqualValues(t, 2, u.calls.Load())
		})
	}
}

type brokenImageWriter struct{ gin.ResponseWriter }

func (w brokenImageWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestImageRecoveryBrokenPipeAndIntentionalGeneration(t *testing.T) {
	for _, scenario := range []string{"broken", "explicit", "normal"} {
		t.Run(scenario, func(t *testing.T) {
			u := &recoveryUpstream{status: 200, body: recoveryResult}
			h, usage := recoveryHandler(t, u)
			for i := range 2 {
				c, out := recoveryRequest(t, context.Background(), 0)
				if scenario == "broken" && i == 0 {
					c.Writer = brokenImageWriter{c.Writer}
				}
				if scenario == "explicit" {
					c.Request.Header.Set("Idempotency-Key", "retry-a")
				}
				h.Images(c)
				if i == 1 {
					require.JSONEq(t, recoveryResult, out.Body.String())
				}
			}
			want := 1
			if scenario == "normal" {
				want = 2
			}
			require.EqualValues(t, want, u.calls.Load())
			require.Len(t, usage, want)
			other, _ := recoveryRequest(t, context.Background(), 0)
			key, _ := middleware.GetAPIKeyFromContext(other)
			key.ID++
			h.Images(other)
			require.EqualValues(t, want+1, u.calls.Load())
		})
	}
}

func TestImageRecoveryAsyncRetryReusesTask(t *testing.T) {
	u := &recoveryUpstream{status: 200, body: recoveryResult, started: make(chan struct{}), release: make(chan struct{})}
	h, usage := recoveryHandler(t, u)
	store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
	tasks := service.NewImageTaskServiceBrowserMemory(store, time.Hour, time.Minute)
	async := NewAsyncImageHandler(tasks, h)
	submit := func() string {
		c, out := recoveryRequest(t, context.Background(), 0)
		c.Request.URL.Path += "/async"
		async.Submit(c)
		require.Equal(t, 202, out.Code, out.Body.String())
		return gjson.GetBytes(out.Body.Bytes(), "task_id").String()
	}
	id := submit()
	require.NotEmpty(t, id)
	select {
	case <-u.started:
	case <-time.After(2 * time.Second):
		t.Fatal("not dispatched")
	}
	require.Equal(t, id, submit())
	close(u.release)
	owner := service.ImageTaskOwner{UserID: 100, APIKeyID: 99}
	require.Eventually(t, func() bool {
		task, err := tasks.GetMetadata(context.Background(), owner, id)
		return err == nil && task.Status == "completed"
	}, 2*time.Second, 10*time.Millisecond)
	require.Equal(t, id, submit())
	for range 2 {
		task, err := tasks.Get(context.Background(), owner, id)
		require.NoError(t, err)
		require.JSONEq(t, recoveryResult, string(task.Result))
	}
	require.EqualValues(t, 1, u.calls.Load())
	require.Len(t, usage, 1)
	stored, err := store.Get(context.Background(), id)
	require.NoError(t, err)
	require.Empty(t, stored.Result)
}

// Mirror the repository write so a network cooldown remains a hard gate,
// independently of the previous request's account preference.
func (r openAIImagesSizeRoutingAccountRepo) SetTempUnschedulable(_ context.Context, id int64, until time.Time, reason string) error {
	for i := range r.accounts {
		if r.accounts[i].ID == id {
			r.accounts[i].TempUnschedulableUntil = &until
			r.accounts[i].TempUnschedulableReason = reason
			return nil
		}
	}
	return service.ErrNoAvailableAccounts
}

func TestImageRecoveryLastEligibleAccount(t *testing.T) {
	for _, tc := range []struct {
		name   string
		second bool
		stream bool
		mode   string
		want   int64
	}{
		{"single", false, false, "500", 1}, {"connection refused", false, false, "connect", 1},
		{"rate limited backup", true, false, "limited", 1}, {"paused backup", true, false, "paused", 1},
		{"unsupported size", true, false, "size", 1}, {"blacklisted backup", true, false, "blocked", 1},
		{"eligible backup", true, false, "500", 2}, {"stream", false, true, "500", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts := []service.Account{newPinnedCodexAccount(1, service.StatusActive, true, false)}
			if tc.second {
				accounts = append(accounts, newPinnedCodexAccount(2, service.StatusActive, tc.mode != "paused", tc.mode == "limited"))
			}
			for i := range accounts {
				accounts[i].Concurrency = 0
			}
			if tc.mode == "size" {
				accounts[1].Extra = map[string]any{service.AccountExtraOpenAIImageSizeTiers: []any{"1K"}}
			}
			u := &requestFailoverAuxiliaryUpstream{successAccount: 99, successBody: recoveryResult, failureMode: tc.mode}
			h := newOpenAIImagesSizeRoutingTestHandler(t, accounts, u)
			h.maxAccountSwitches = 0
			ctx := context.Background()
			if tc.mode == "blocked" {
				ctx = service.WithUserAccountBlacklist(ctx, []int64{2})
			}
			invoke := func(ctx context.Context) *httptest.ResponseRecorder {
				fields := []string{"size", "3840x2160"}
				if tc.stream {
					fields = append(fields, "stream", "true")
				}
				c, out := recoveryRequest(t, ctx, 0, fields...)
				h.Images(c)
				return out
			}
			first := invoke(ctx)
			require.Equal(t, http.StatusBadGateway, first.Code, first.Body.String())
			require.Equal(t, []int64{1}, u.calls)
			u.successAccount = tc.want
			if tc.mode == "connect" {
				require.NotNil(t, accounts[0].TempUnschedulableUntil)
				require.True(t, time.Now().Before(*accounts[0].TempUnschedulableUntil))
				duringCooldown := invoke(ctx)
				require.GreaterOrEqual(t, duringCooldown.Code, 400)
				require.NotContains(t, duringCooldown.Body.String(), "image_outcome_unknown")
				require.Equal(t, []int64{1}, u.calls)
				accounts[0].TempUnschedulableUntil = nil
				accounts[0].TempUnschedulableReason = ""
			}
			if tc.mode == "blocked" {
				out := invoke(service.WithUserAccountBlacklist(ctx, []int64{1, 2}))
				require.GreaterOrEqual(t, out.Code, 400)
				require.Len(t, u.calls, 1)
			}
			out := invoke(ctx)
			require.Equal(t, 200, out.Code, out.Body.String())
			require.Equal(t, []int64{1, tc.want}, u.calls)
		})
	}
}

func TestImageRecoveryUnkeyedRetryAfterTerminal504(t *testing.T) {
	for _, backup := range []bool{false, true} {
		a := newPinnedCodexAccount(1, service.StatusActive, true, false)
		a.Concurrency = 0
		accounts := []service.Account{a}
		if backup {
			b := a
			b.ID = 2
			b.Priority = 2
			accounts = append(accounts, b)
		}
		u := &recoveryUpstream{status: 504, body: `{"error":{"message":"gateway timeout"}}`}
		h := newOpenAIImagesSizeRoutingTestHandler(t, accounts, u)
		c, out := recoveryRequest(t, context.Background(), 0)
		h.Images(c)
		require.Equal(t, 504, out.Code)
		require.EqualValues(t, 1, u.calls.Load(), "no automatic paid replay")
		u.status = 200
		u.body = recoveryResult
		c, out = recoveryRequest(t, context.Background(), 0)
		h.Images(c)
		require.Equal(t, 200, out.Code, out.Body.String())
		require.EqualValues(t, 2, u.calls.Load())
	}
}

func TestImageRecoveryAsyncNewAttemptAfterDefinitiveFailure(t *testing.T) {
	a := newPinnedCodexAccount(1, service.StatusActive, true, false)
	a.Concurrency = 0
	u := &recoveryUpstream{status: 500, body: `{"error":{"message":"failed"}}`}
	h := newOpenAIImagesSizeRoutingTestHandler(t, []service.Account{a}, u)
	store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
	tasks := service.NewImageTaskServiceBrowserMemory(store, time.Hour, time.Minute)
	async := NewAsyncImageHandler(tasks, h)
	ctx := context.Background()
	owner := service.ImageTaskOwner{UserID: 100, APIKeyID: 99}
	submit := func() string {
		c, out := recoveryRequest(t, ctx, 0)
		c.Request.URL.Path += "/async"
		async.Submit(c)
		require.Equal(t, 202, out.Code, out.Body.String())
		id := gjson.GetBytes(out.Body.Bytes(), "task_id").String()
		require.NotEmpty(t, id)
		return id
	}
	wait := func(id, status string) {
		t.Helper()
		require.Eventually(t, func() bool {
			task, err := tasks.GetMetadata(ctx, owner, id)
			return err == nil && task.Status == status
		}, 2*time.Second, 10*time.Millisecond)
	}
	first := submit()
	wait(first, service.ImageTaskStatusFailed)
	require.EqualValues(t, 1, u.calls.Load())
	u.status, u.body = 200, recoveryResult
	var second string
	// The old task becomes pollable just before its owner releases the lease.
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		second = submit()
		if second != first {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	require.NotEqual(t, first, second)
	wait(second, service.ImageTaskStatusCompleted)
	wait(first, service.ImageTaskStatusFailed)
	require.Equal(t, second, submit())
	require.EqualValues(t, 2, u.calls.Load())
}

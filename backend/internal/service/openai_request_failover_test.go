//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func requestFailedAccounts(t *testing.T, svc *OpenAIGatewayService, key string) map[int64]struct{} {
	t.Helper()
	accounts, err := svc.OpenAIRequestFailedAccounts(context.Background(), key)
	require.NoError(t, err)
	return accounts
}

func TestOpenAIRequestFailoverBufferedReadExclusions(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, ErrUpstreamResponseBodyTooLarge} {
		c, _ := newNonStreamingFailoverContext(t)
		got := (&OpenAIGatewayService{}).newOpenAIBufferedReadFailoverError(context.Background(), c, &Account{Platform: PlatformOpenAI}, &http.Response{Header: make(http.Header)}, cause)
		require.ErrorIs(t, got, cause)
		var failover *UpstreamFailoverError
		require.False(t, errors.As(got, &failover))
	}
}

func TestOpenAIRequestFailoverIdentityAndIsolation(t *testing.T) {
	group := int64(103)
	body := []byte(`{"model":"gpt-6.1-sol","input":"hello","reasoning":{"effort":"max"}}`)
	key := OpenAIRequestFailoverKey(129, &group, "gpt-6.1-sol", "session-a", "/v1/responses", body)
	reordered := []byte(`{ "reasoning":{"effort":"max"},"input":"hello","model":"gpt-6.1-sol" }`)
	require.Equal(t, key, OpenAIRequestFailoverKey(129, &group, "gpt-6.1-sol", "session-a", "/v1/responses", reordered))
	otherGroup := int64(104)
	for _, other := range []string{
		OpenAIRequestFailoverKey(130, &group, "gpt-6.1-sol", "session-a", "/v1/responses", body),
		OpenAIRequestFailoverKey(129, &otherGroup, "gpt-6.1-sol", "session-a", "/v1/responses", body),
		OpenAIRequestFailoverKey(129, &group, "gpt-6.2-sol", "session-a", "/v1/responses", body),
		OpenAIRequestFailoverKey(129, &group, "gpt-6.1-sol", "session-b", "/v1/responses", body),
		OpenAIRequestFailoverKey(129, &group, "gpt-6.1-sol", "session-a", "/v1/messages", body),
		OpenAIRequestFailoverKey(129, &group, "gpt-6.1-sol", "session-a", "/v1/responses", []byte(`{"input":"different"}`)),
	} {
		require.NotEqual(t, key, other)
	}
	require.Len(t, key, 64)
}

func TestOpenAIRequestFailoverMultipartIdentity(t *testing.T) {
	first := &OpenAIImagesRequest{Multipart: true, Prompt: "edit", ContentType: "multipart/form-data; boundary=first", Body: []byte("first boundary"), Uploads: []OpenAIImagesUpload{{FieldName: "image", FileName: "image.png", Data: []byte("first image")}}}
	second := *first
	second.ContentType = "multipart/form-data; boundary=second"
	second.Body = []byte("second boundary")
	require.Equal(t, first.FailoverRequestIdentity(), second.FailoverRequestIdentity())
	second.Uploads = []OpenAIImagesUpload{{FieldName: "image", FileName: "image.png", Data: []byte("other image")}}
	require.NotEqual(t, first.FailoverRequestIdentity(), second.FailoverRequestIdentity())
	require.Equal(t, []byte("first image"), first.Uploads[0].Data)
}

func TestOpenAIRequestFailoverConcurrentMemoryExpiryAndSuccess(t *testing.T) {
	svc := &OpenAIGatewayService{}
	ctx := context.Background()
	var wg sync.WaitGroup
	for id := int64(1); id <= 50; id++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			svc.openaiRequestFailoverMu.Lock()
			defer svc.openaiRequestFailoverMu.Unlock()
			svc.rememberOpenAIRequestFailedAccountLocked("a", id)
		}()
	}
	wg.Wait()
	require.Len(t, requestFailedAccounts(t, svc, "a"), 50)
	require.Empty(t, requestFailedAccounts(t, svc, "b"))
	copy := requestFailedAccounts(t, svc, "a")
	delete(copy, 1)
	require.Len(t, requestFailedAccounts(t, svc, "a"), 50)
	entry := svc.openaiRequestFailovers["a"]
	entry.expiresAt = time.Now().Add(-time.Second)
	svc.openaiRequestFailovers["a"] = entry
	require.Empty(t, requestFailedAccounts(t, svc, "a"))
	svc.rememberOpenAIRequestFailedAccountLocked("a", 1)
	svc.ClearOpenAIRequestFailures(ctx, "a")
	require.Empty(t, requestFailedAccounts(t, svc, "a"))
}

func TestOpenAIRequestFailoverIgnoresClientAndRequestErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		cancel   bool
		remember bool
	}{
		{"upstream", &UpstreamFailoverError{StatusCode: 502}, false, true},
		{"no_next_account", &UpstreamFailoverError{StatusCode: 400, NextAccountAction: NextAccountStop}, false, false},
		{"request_error", errors.New("invalid required parameter"), false, false},
		{"cancel_before_reply", context.Canceled, true, false},
		{"cancel_with_upstream_failure", &UpstreamFailoverError{StatusCode: 502}, true, true},
		{"cancel_during_transport", fmt.Errorf("wrapped: %w", &UpstreamFailoverError{StatusCode: 502, transportOutcomeUnknown: true}), true, false},
		{"cancel_after_read_error", fmt.Errorf("%w: %w", ErrImageOutcomeUnknown, &UpstreamFailoverError{StatusCode: 502}), true, false},
		{"cancel_after_price_rejection", fmt.Errorf("rejected: %w", ErrModelPricingUnavailable), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &OpenAIGatewayService{}
			c, _ := newNonStreamingFailoverContext(t)
			ctx, cancel := context.WithCancel(c.Request.Context())
			defer cancel()
			c.Request = c.Request.WithContext(ctx)
			if tc.cancel {
				cancel()
			}
			r := NewOpenAIRequestPreference("a", nil)
			account := &Account{ID: 1, Platform: PlatformOpenAI}
			ok, err := svc.BeginOpenAIRequestAttempt(context.Background(), r, account)
			require.NoError(t, err)
			require.True(t, ok)
			svc.RememberOpenAIRequestFailure(c, r, account, tc.err)
			require.Equal(t, tc.remember, len(requestFailedAccounts(t, svc, "a")) == 1)
			_, held := svc.openaiRequestClaims[openAIRequestClaimKey{"a", account.ID}]
			require.Equal(t, tc.cancel && !tc.remember && !errors.Is(tc.err, ErrModelPricingUnavailable), held)
		})
	}
}

type failedRequestCache struct{ GatewayCache }

func (*failedRequestCache) GetOpenAIRequestFailedAccounts(context.Context, string) ([]int64, error) {
	return nil, fmt.Errorf("cache offline")
}
func (*failedRequestCache) ClaimOpenAIRequestAccount(context.Context, string, int64, string, time.Duration) (bool, error) {
	return false, fmt.Errorf("cache offline")
}
func (*failedRequestCache) FinishOpenAIRequestAccount(context.Context, string, int64, string, bool, time.Duration) error {
	return fmt.Errorf("cache offline")
}
func (*failedRequestCache) ClearOpenAIRequestFailedAccounts(context.Context, string) error {
	return fmt.Errorf("cache offline")
}

func TestOpenAIRequestFailoverCacheFailureStopsRotation(t *testing.T) {
	svc := &OpenAIGatewayService{cache: &failedRequestCache{}}
	svc.rememberOpenAIRequestFailedAccountLocked("a", 1)
	accounts, err := svc.OpenAIRequestFailedAccounts(context.Background(), "a")
	require.ErrorContains(t, err, "cache offline")
	require.Empty(t, accounts, "do not fall back to a stale local cache")
	claimed, err := svc.BeginOpenAIRequestAttempt(context.Background(), NewOpenAIRequestPreference("a", nil), &Account{ID: 2, Platform: PlatformOpenAI})
	require.ErrorContains(t, err, "cache offline")
	require.False(t, claimed)
	svc.ClearOpenAIRequestFailures(context.Background(), "a")
	accounts, err = svc.OpenAIRequestFailedAccounts(context.Background(), "a")
	require.Error(t, err)
	require.Empty(t, accounts)
}

func TestOpenAIRequestFailoverConcurrentReservation(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := &Account{ID: 1, Platform: PlatformOpenAI}
	results := make(chan *OpenAIRequestRotation, 50)
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := NewOpenAIRequestPreference("a", nil)
			claimed, err := svc.BeginOpenAIRequestAttempt(context.Background(), r, account)
			require.NoError(t, err)
			if claimed {
				results <- r
			}
		}()
	}
	wg.Wait()
	close(results)
	require.Len(t, results, 1)
	winner := <-results
	c, _ := newNonStreamingFailoverContext(t)
	svc.RememberOpenAIRequestFailure(c, winner, account, errors.New("invalid request"))
	claimed, err := svc.BeginOpenAIRequestAttempt(context.Background(), NewOpenAIRequestPreference("a", nil), account)
	require.NoError(t, err)
	require.True(t, claimed, "input errors release the reservation")
}

func TestOpenAIRequestFailoverPreferenceProtectsHardExclusions(t *testing.T) {
	ctx := context.Background()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	r := NewOpenAIRequestPreference("a", map[int64]struct{}{1: {}, 2: {}})
	r.Excluded[7] = struct{}{}
	require.False(t, r.RetrySelection(ctx, nil, errors.New("database offline")))
	require.False(t, r.RetrySelection(cancelled, nil, ErrNoAvailableAccounts))
	require.False(t, r.RetrySelection(ctx, &AccountSelectionResult{Account: &Account{ID: 3}}, nil))
	require.True(t, r.RetrySelection(ctx, nil, fmt.Errorf("wrapped: %w", ErrNoAvailableAccounts)))
	require.Equal(t, map[int64]struct{}{7: {}}, r.Excluded)
	require.False(t, r.RetrySelection(ctx, nil, ErrNoAvailableAccounts))
	svc := &OpenAIGatewayService{}
	account := &Account{ID: 1, Platform: PlatformOpenAI}
	ok, err := svc.BeginOpenAIRequestAttempt(ctx, r, account)
	require.NoError(t, err)
	require.True(t, ok)
	require.Len(t, r.Excluded, 3)
	claimed := svc.openaiRequestClaims[openAIRequestClaimKey{"a", 1}]
	svc.ClearOpenAIRequestFailures(ctx, "a")
	ok, err = svc.BeginOpenAIRequestAttempt(ctx, NewOpenAIRequestPreference("a", nil), account)
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, claimed, svc.openaiRequestClaims[openAIRequestClaimKey{"a", 1}])
	c, _ := newNonStreamingFailoverContext(t)
	svc.RememberOpenAIRequestFailure(c, r, account, &UpstreamFailoverError{StatusCode: 500})
	deadline := svc.openaiRequestFailovers["a"].expiresAt
	next, err := svc.NewOpenAIRequestRotation(ctx, "a")
	require.NoError(t, err)
	require.Contains(t, next.Excluded, int64(1))
	require.Equal(t, deadline, svc.openaiRequestFailovers["a"].expiresAt)
	ok, err = svc.BeginOpenAIRequestAttempt(ctx, next, &Account{ID: 2, Platform: PlatformOpenAI})
	require.NoError(t, err)
	require.True(t, ok)
	require.False(t, next.RetrySelection(ctx, nil, ErrNoAvailableAccounts), "do not re-enter the old pool after starting a new attempt")
}

func TestOpenAIRequestFailoverActiveBackupOnlyRelaxesHistory(t *testing.T) {
	ctx := context.Background()
	svc := &OpenAIGatewayService{}
	account := func(id int64) *Account { return &Account{ID: id, Platform: PlatformOpenAI} }
	first := NewOpenAIRequestPreference("key", nil)
	ok, err := svc.BeginOpenAIRequestAttempt(ctx, first, account(2))
	require.NoError(t, err)
	require.True(t, ok)
	fresh := NewOpenAIRequestPreference("key", map[int64]struct{}{1: {}})
	ok, err = svc.BeginOpenAIRequestAttempt(ctx, fresh, account(2))
	require.NoError(t, err)
	require.False(t, ok)
	fresh.Excluded[2] = struct{}{}
	require.True(t, fresh.RetrySelection(ctx, nil, ErrNoAvailableAccounts))
	require.NotContains(t, fresh.Excluded, int64(1))
	require.Contains(t, fresh.Excluded, int64(2))
	ok, err = svc.BeginOpenAIRequestAttempt(ctx, fresh, account(1))
	require.NoError(t, err)
	require.True(t, ok)
	require.False(t, fresh.RetrySelection(ctx, nil, ErrNoAvailableAccounts))
	k := openAIRequestClaimKey{"key", 2}
	claim := svc.openaiRequestClaims[k]
	claim.expiresAt = time.Now().Add(-time.Second)
	svc.openaiRequestClaims[k] = claim
	later := NewOpenAIRequestPreference("key", nil)
	ok, err = svc.BeginOpenAIRequestAttempt(ctx, later, account(2))
	require.NoError(t, err)
	require.True(t, ok)
	svc.finishOpenAIRequestAttempt(ctx, first, 2, true)
	require.Equal(t, later.owner, svc.openaiRequestClaims[k].owner)
	require.Empty(t, requestFailedAccounts(t, svc, "key"))
}

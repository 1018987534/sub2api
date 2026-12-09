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
		go func() { defer wg.Done(); svc.rememberOpenAIRequestFailedAccount(ctx, "a", id) }()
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
	svc.rememberOpenAIRequestFailedAccount(ctx, "a", 1)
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
		{"client_cancel", &UpstreamFailoverError{StatusCode: 502}, true, false},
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
			svc.RememberOpenAIRequestFailure(c, "a", &Account{ID: 1, Platform: PlatformOpenAI}, tc.err)
			require.Equal(t, tc.remember, len(requestFailedAccounts(t, svc, "a")) == 1)
		})
	}
}

type failedRequestCache struct{ GatewayCache }

func (*failedRequestCache) GetOpenAIRequestFailedAccounts(context.Context, string) ([]int64, error) {
	return nil, fmt.Errorf("cache offline")
}
func (*failedRequestCache) AddOpenAIRequestFailedAccount(context.Context, string, int64, time.Duration) error {
	return fmt.Errorf("cache offline")
}
func (*failedRequestCache) ClaimOpenAIRequestAccount(context.Context, string, int64, time.Duration) (bool, error) {
	return false, fmt.Errorf("cache offline")
}
func (*failedRequestCache) ReleaseOpenAIRequestAccount(context.Context, string, int64) error {
	return fmt.Errorf("cache offline")
}
func (*failedRequestCache) ClearOpenAIRequestFailedAccounts(context.Context, string) error {
	return fmt.Errorf("cache offline")
}

func TestOpenAIRequestFailoverCacheFailureRetainsLocalFailures(t *testing.T) {
	svc := &OpenAIGatewayService{cache: &failedRequestCache{}}
	svc.rememberOpenAIRequestFailedAccount(context.Background(), "a", 1)
	accounts, err := svc.OpenAIRequestFailedAccounts(context.Background(), "a")
	require.ErrorContains(t, err, "cache offline")
	require.Contains(t, accounts, int64(1))
	claimed, err := svc.BeginOpenAIRequestAttempt(context.Background(), "a", &Account{ID: 2, Platform: PlatformOpenAI})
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
	results := make(chan bool, 50)
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claimed, err := svc.BeginOpenAIRequestAttempt(context.Background(), "a", account)
			require.NoError(t, err)
			results <- claimed
		}()
	}
	wg.Wait()
	close(results)
	winners := 0
	for claimed := range results {
		if claimed {
			winners++
		}
	}
	require.Equal(t, 1, winners)
	c, _ := newNonStreamingFailoverContext(t)
	svc.RememberOpenAIRequestFailure(c, "a", account, errors.New("invalid request"))
	claimed, err := svc.BeginOpenAIRequestAttempt(context.Background(), "a", account)
	require.NoError(t, err)
	require.True(t, claimed, "input errors release the reservation")
}

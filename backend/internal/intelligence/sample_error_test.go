package intelligence

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDubiasFailureDiagnosticsAreBoundedAndPrivate(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		err        error
		status     int
	}{
		{"HTTP failure", "http_error", &SampleError{Code: "http_error", HTTPStatus: 429}, 429},
		{"wrapped HTTP failure", "http_error", fmt.Errorf("secret-provider: %w", &SampleError{Code: "http_error", HTTPStatus: 503}), 503},
		{"malformed response", "response_invalid", &SampleError{Code: "response_invalid"}, 0},
		{"oversized response", "response_too_large", &SampleError{Code: "response_too_large"}, 0},
		{"platform admission is not an account failure", "fixed_account_admission_rejected", &SampleError{Code: "fixed_account_admission_rejected"}, 0},
		{"deadline", "timeout", context.DeadlineExceeded, 0},
		{"cancelled", "cancelled", context.Canceled, 0},
		{"untrusted message", "request_failed", errors.New("sk-secret https://secret-provider.invalid"), 0},
		{"untrusted category", "request_failed", &SampleError{Code: "sk-secret https://secret-provider.invalid", HTTPStatus: 429}, 0},
		{"invalid HTTP status", "request_failed", &SampleError{Code: "http_error", HTTPStatus: 999}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			r := RunDubias(context.Background(), DefaultConfig(1), func(_ context.Context, _ Config, sample *Record) (string, error) {
				calls++
				sample.AccountID, sample.RequestID = 42, "private-request-id"
				return "", tc.err
			}, fixtureDubiasLoader)
			require.Equal(t, 1, calls, "failed samples must not retry or switch accounts")
			require.Equal(t, "error", r.Status)
			require.Equal(t, "sample_failed", r.Error)
			require.Len(t, r.Fingerprint.Samples, 1)
			require.Equal(t, tc.code, r.Fingerprint.Samples[0].ErrorCode)
			require.Equal(t, tc.status, r.Fingerprint.Samples[0].HTTPStatus)
			require.NotContains(t, r.Answer, "sk-secret")
			require.NotContains(t, r.Answer, "secret-provider")
			require.Equal(t, tc.code, DecodeDubias(r.Answer).Samples[0].ErrorCode)
			c := DefaultConfig(1)
			r.Config = &c
			require.NotContains(t, PublicAnswer(r), "private-request-id")
			require.NotContains(t, PublicAnswer(r), tc.code)
		})
	}
}

func TestDubiasHTTPFailureKeepsSafeDiagnosticAndStopsSampling(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTooManyRequests, http.StatusOK} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.Header().Set("X-Client-Request-ID", "fixture-request")
				w.WriteHeader(status)
				_, _ = w.Write([]byte("secret-provider sk-secret invalid response"))
			}))
			defer server.Close()
			p := HTTPProbe{Endpoint: server.URL, LoadDubias: fixtureDubiasLoader, Resolve: func(context.Context, Config) (string, error) { return "fixture-key", nil }}
			r := p.Run(context.Background(), DefaultConfig(1))
			require.Equal(t, 1, calls)
			require.Equal(t, "sample_failed", r.Error)
			sample := r.Fingerprint.Samples[0]
			require.Equal(t, "client:fixture-request", sample.RequestID)
			if status == http.StatusOK {
				require.Equal(t, "response_invalid", sample.ErrorCode)
				require.Zero(t, sample.HTTPStatus)
			} else {
				require.Equal(t, "http_error", sample.ErrorCode)
				require.Equal(t, status, sample.HTTPStatus)
			}
			require.NotContains(t, r.Answer, "secret-provider")
			require.NotContains(t, r.Answer, "sk-secret")
		})
	}
}

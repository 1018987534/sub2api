package intelligence

import (
	"context"
	"errors"
)

// SampleError retains only an allowlisted failure category and HTTP status.
// Provider messages, addresses and credentials must never enter diagnostics.
type SampleError struct {
	Code       string
	HTTPStatus int
}

func (e *SampleError) Error() string { return "检测采样调用失败" }

func sampleFailureDiagnostic(ctx context.Context, err error) (string, int) {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout", 0
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled", 0
	}
	var failure *SampleError
	if errors.As(err, &failure) && failure != nil {
		switch failure.Code {
		case "http_error":
			if failure.HTTPStatus >= 300 && failure.HTTPStatus <= 599 {
				return failure.Code, failure.HTTPStatus
			}
		case "network_error", "response_invalid", "response_too_large", "credential_unavailable", "endpoint_unavailable", "request_invalid", "fixed_account_admission_rejected",
			"stream_limited", "stream_temporary", "stream_interrupted", "stream_rejected", "stream_invalid_request", "stream_failed":
			return failure.Code, 0
		}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "timeout", 0
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return "cancelled", 0
	}
	return "request_failed", 0
}

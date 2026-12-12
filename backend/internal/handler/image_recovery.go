package handler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const asyncImageExecutionKey = "async_image_execution"

type imageExecution struct {
	keepTimeout bool
	lease       *service.ImageRequestLease
	state       string
	body        []byte
}

func (e *imageExecution) finish(ctx context.Context) { e.lease.Finish(ctx, e.state, e.body) }

func asyncImageExecution(c *gin.Context) *imageExecution {
	value, _ := c.Get(asyncImageExecutionKey)
	execution, _ := value.(*imageExecution)
	return execution
}

func imageOperationID(c *gin.Context) string {
	if id := strings.TrimSpace(c.GetHeader("Idempotency-Key")); id != "" {
		return "key:" + id
	}
	if id := strings.TrimSpace(c.GetHeader("X-Codex-Image-Turn-Id")); id != "" {
		return "turn:" + id
	}
	return ""
}

func (h *OpenAIGatewayHandler) beginImage(c *gin.Context, apiKey *service.APIKey, userID int64, parsed *service.OpenAIImagesRequest, model, session, taskID string) (*imageExecution, *service.ImageRequestReplay) {
	body := parsed.Body
	if parsed.Multipart {
		body = parsed.FailoverRequestIdentity()
	}
	legacyKey := service.OpenAIRequestFailoverKey(apiKey.ID, apiKey.GroupID, model, session, parsed.Endpoint, body)
	key := service.HashUsageRequestPayload([]byte(fmt.Sprintf("%d:%s:%s:%q", userID, legacyKey, parsed.MultipartDigest(), imageOperationID(c))))
	lease, replay, err := h.gatewayService.BeginImageRequest(c.Request.Context(), key, legacyKey, taskID, parsed.N)
	if err != nil {
		imageTaskJSONError(c, http.StatusServiceUnavailable, "image_state_unavailable", "Cannot check the previous image request; no new generation was started")
		return nil, nil
	}
	if replay != nil {
		return nil, replay
	}
	return &imageExecution{lease: lease, keepTimeout: taskID != "" || imageOperationID(c) != ""}, nil
}

func writeImageReplay(c *gin.Context, replay *service.ImageRequestReplay) {
	if replay == nil {
		return
	}
	c.Header("Cache-Control", "no-store")
	if replay.TaskID != "" {
		c.Header("Location", imageTaskPollURL(c.Request.URL.Path, replay.TaskID))
		imageTaskJSONError(c, http.StatusConflict, "image_task_exists", "An image task already exists; retrieve it at the Location URL")
		return
	}
	if replay.State == service.ImageDelivered && len(replay.Body) > 0 {
		c.Header("X-Image-Replayed", "true")
		c.Data(http.StatusOK, "application/json", replay.Body)
		return
	}
	if replay.Remaining > 0 {
		c.Header("Retry-After", strconv.Itoa(int((replay.Remaining+time.Second-1)/time.Second)))
	}
	switch replay.State {
	case service.ImageProcessing:
		c.Header("Retry-After", "3")
		imageTaskJSONError(c, http.StatusConflict, "image_in_progress", "This image request is still processing; no duplicate generation was started")
	case service.ImageTimeout:
		imageTaskJSONError(c, http.StatusGatewayTimeout, "image_upstream_timeout", "The previous image request timed out upstream; no new generation was started")
	case service.ImageFailed:
		imageTaskJSONError(c, http.StatusServiceUnavailable, "image_previous_failure", "The previous image request failed; retry after the cooldown")
	case service.ImageUnavailable:
		imageTaskJSONError(c, http.StatusGone, "image_result_unavailable", "Image completed but is unavailable on this instance; do not automatically resubmit")
	default:
		imageTaskJSONError(c, http.StatusConflict, "image_outcome_unknown", "The previous image request may have run; do not automatically resubmit")
	}
}

// Installed below the JSON heartbeat writer. The final image is a single
// buffered c.Data write. Never retain heartbeat whitespace or raw error pages.
type imageDeliveryWriter struct {
	gin.ResponseWriter
	ctx   context.Context
	keep  bool
	multi bool
	body  []byte
}

func (w *imageDeliveryWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	partial := w.multi && gjson.GetBytes(p, "partial_error.code").String() == "image_partial_result"
	if (err != nil || n != len(p) || w.ctx.Err() != nil || w.keep || partial) && len(bytes.TrimSpace(p)) > 0 && w.Status()/100 == 2 && service.ValidImageResponse(p) {
		w.body = bytes.Clone(p)
	}
	return n, err
}

// Do not start a second paid attempt when the supplier might already have
// generated the image. Client cancellation affects delivery, not the outcome.
func (e *imageExecution) observe(c *gin.Context, accountID int64, err error, delivery *imageDeliveryWriter) bool {
	if err == nil {
		e.state = ""
		if delivery != nil && len(delivery.body) > 0 {
			e.state, e.body = service.ImageDelivered, delivery.body
		}
		return false
	}
	var failover *service.UpstreamFailoverError
	var imageErr *service.OpenAIImagesUpstreamError
	var plugin *service.PluginTransportError
	switch {
	case errors.As(err, &plugin) && plugin.RequestSent, errors.Is(err, service.ErrImageOutcomeUnknown), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		e.state = service.ImageUncertain
	case errors.As(err, &failover):
		if failover.Reason == service.OpenAIImagesInsufficientBalanceReason {
			e.state = ""
			return false
		}
		if failover.StatusCode != http.StatusGatewayTimeout {
			e.state = ""
			if failover.ShouldRetryNextAccount() {
				e.state = service.ImageFailed
				e.lease.PreferAlternativeTo(accountID)
			}
			return false
		}
		e.state = service.ImageTimeout
	case errors.As(err, &imageErr):
		if imageErr.StatusCode == http.StatusGatewayTimeout {
			e.state = service.ImageTimeout
			break
		}
		e.state = ""
		if service.IsOpenAIImagesRetryableUpstreamError(imageErr) {
			e.state = service.ImageFailed
			e.lease.PreferAlternativeTo(accountID)
		}
		return false
	default:
		// No account failure was established. A local rejection must not
		// create a blanket retry cooldown. Ambiguous sends are handled above.
		e.state = ""
		return false
	}
	if !failoverClientGone(c) && service.OpenAIImagesJSONKeepaliveAdjustedWrittenSize(c) < 0 {
		if e.state == service.ImageTimeout {
			imageTaskJSONError(c, http.StatusGatewayTimeout, "image_upstream_timeout", "Image request timed out upstream; do not automatically resubmit")
		} else {
			imageTaskJSONError(c, http.StatusBadGateway, "image_outcome_unknown", "No complete image response was received; do not automatically resubmit")
		}
	}
	// A terminal upstream 504 ends this attempt. Never auto-rotate it. A
	// fresh unkeyed POST may try again; an explicit operation ID or task
	// keeps its timeout result so delivery retries cannot silently bill twice.
	if e.state == service.ImageTimeout && !e.keepTimeout {
		e.lease.PreferAlternativeTo(accountID)
		e.state = service.ImageFailed
	}
	return true
}

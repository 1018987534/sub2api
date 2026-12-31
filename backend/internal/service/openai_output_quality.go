package service

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/outputquality"
	"github.com/gin-gonic/gin"
	"strings"
)

// Scope is the authenticated group platform, never the model or account name.
// No repository/cache lookup is permitted here.
func (s *OpenAIGatewayService) beginOutputQuality(c *gin.Context, account *Account, model, upstreamRequestID string) outputquality.Attempt {
	if s == nil || s.outputQuality == nil || c == nil || c.Request == nil || account == nil {
		return outputquality.Attempt{}
	}
	key := getAPIKeyFromContext(c)
	if key == nil || key.Group == nil || key.Group.Platform != PlatformOpenAI {
		return outputquality.Attempt{}
	}
	ctx := c.Request.Context()
	clientID, _ := ctx.Value(ctxkey.ClientRequestID).(string)
	localID, _ := ctx.Value(ctxkey.RequestID).(string)
	return s.outputQuality.Begin(key.Group.Platform, outputquality.Meta{AccountID: account.ID, APIKeyID: key.ID, GroupID: key.Group.ID, ClientRequestID: strings.TrimSpace(clientID), LocalRequestID: strings.TrimSpace(localID), UpstreamRequestID: strings.TrimSpace(upstreamRequestID), Model: model})
}

// The buffer already belongs to forwarding. Inspect it without retaining it.
func observeOutputQualityBody(a *outputquality.Attempt, body []byte) {
	if bodyHasSSEFraming(body) {
		forEachOpenAISSEFrame(string(body), func(eventType string, payload []byte) { a.Observe(payload, eventType) })
	} else {
		a.ObserveJSON(body)
	}
}

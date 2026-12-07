package service

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

const openAIErrorModelName = `[\x22'\x60]?[a-z0-9][a-z0-9._:/-]*[\x22'\x60]?`
const openAIErrorRequestedModel = `(?:the )?(?:requested )?model(?: ` + openAIErrorModelName + `)?`

var openAIModelCapabilityMessage = regexp.MustCompile(`(?i)^(?:` + openAIErrorRequestedModel +
	` (?:is not supported(?: (?:by|on) this account)?|(?:was )?not found|does not exist(?: or you do not have access to it)?|is not enabled for this account)` +
	`|unknown (?:provider for model|model) ` + openAIErrorModelName +
	`|no (?:configured )?channels? (?:supports?|(?:is |are )?configured for) ` + openAIErrorRequestedModel +
	`|(?:you|this account) (?:do(?:es)? not have access to|cannot access) ` + openAIErrorRequestedModel + `)[.!]?$`)

var openAIModelCapabilityTemporary = regexp.MustCompile(`(?i)\b(?:temporar(?:y|ily)|currently|capacity|overload(?:ed)?|busy|rate[ _-]?limit(?:ed)?|try again|retry later)\b`)

// Classify only upstream error envelopes, never echoed inputs or an HTTP status
// alone. In particular "no available channel" can mean temporary capacity loss.
func isOpenAIUpstreamModelCapabilityFailure(status int, body []byte) bool {
	switch status {
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		return false
	}
	if len(body) == 0 || len(body) > 64<<10 {
		return false
	}
	capability, conflict := openAIModelCapabilityEvidence(body, 0, false)
	return capability && !conflict
}

func openAIModelCapabilityEvidence(raw []byte, depth int, allowMessage bool) (capability, conflict bool) {
	if len(raw) == 0 || depth > 5 {
		return false, false
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		text = strings.TrimSpace(text)
		if strings.HasPrefix(text, "{") {
			return openAIModelCapabilityEvidence([]byte(text), depth+1, false)
		}
		if allowMessage {
			return openAIModelCapabilityMessage.MatchString(text), openAIModelCapabilityTemporary.MatchString(text)
		}
		return false, false
	}
	var envelope struct {
		Code, Type, Param                    json.RawMessage
		Error, Response, Body, Cause, Detail json.RawMessage
		Message                              json.RawMessage
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return false, false
	}
	if param := openAIModelCapabilityField(envelope.Param); param != "" && param != "model" {
		return false, true
	}
	for _, tag := range []json.RawMessage{envelope.Code, envelope.Type} {
		switch openAIModelCapabilityField(tag) {
		case "model_not_found", "model_not_supported", "unsupported_model", "invalid_model", "model_access_denied", "model_permission_denied":
			capability = true
		case "server_is_overloaded", "overloaded_error", "rate_limit_exceeded", "capacity_exhausted", "insufficient_quota":
			conflict = true
		}
	}
	for _, nested := range []struct {
		raw     json.RawMessage
		message bool
	}{
		{envelope.Error, true}, {envelope.Response, false}, {envelope.Body, false}, {envelope.Cause, true},
		{envelope.Detail, true}, {envelope.Message, true},
	} {
		ok, veto := openAIModelCapabilityEvidence(nested.raw, depth+1, nested.message)
		capability = capability || ok
		conflict = conflict || veto
	}
	return capability, conflict
}

func openAIModelCapabilityField(raw json.RawMessage) string {
	var text string
	_ = json.Unmarshal(raw, &text)
	return strings.ToLower(strings.TrimSpace(text))
}

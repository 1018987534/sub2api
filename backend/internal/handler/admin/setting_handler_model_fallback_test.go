//go:build unit

package admin

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestSettingHandlerOpenAIModelFallbackRoundTrip(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{})
	for _, tc := range []struct {
		body    map[string]any
		enabled bool
		model   string
	}{
		{map[string]any{"openai_model_fallback_enabled": true, "openai_model_fallback_model": " gpt-6.1-sol "}, true, "gpt-6.1-sol"},
		{map[string]any{"site_name": "Other setting"}, true, "gpt-6.1-sol"},
		{map[string]any{"openai_model_fallback_model": "custom-gpt"}, true, "custom-gpt"},
		{map[string]any{"openai_model_fallback_enabled": false}, false, "custom-gpt"},
		{map[string]any{"openai_model_fallback_model": ""}, false, "gpt-6.1-sol"},
	} {
		rec := doUpdateSettings(t, h, tc.body, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var envelope struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
		require.Equal(t, tc.enabled, envelope.Data[service.SettingKeyOpenAIModelFallbackEnabled])
		require.Equal(t, tc.model, envelope.Data[service.SettingKeyOpenAIModelFallbackModel])
		require.Equal(t, tc.model, repo.values[service.SettingKeyOpenAIModelFallbackModel])
	}
}

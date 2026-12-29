//go:build unit

package admin

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSettingHandlerIgnoresRemovedGPTFallback(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		"openai_model_fallback_enabled": "true",
		"openai_model_fallback_model":   "gpt-6.1-sol",
	})
	rec := doUpdateSettings(t, h, map[string]any{
		"site_name":                     "Default model routing",
		"openai_model_fallback_enabled": false,
		"openai_model_fallback_model":   "must-not-be-saved",
	}, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var envelope struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
	require.NotContains(t, envelope.Data, "openai_model_fallback_enabled")
	require.NotContains(t, envelope.Data, "openai_model_fallback_model")
	require.Equal(t, "Default model routing", envelope.Data["site_name"])
	require.Equal(t, "true", repo.values["openai_model_fallback_enabled"], "retired settings are ignored rather than maintained")
	require.Equal(t, "gpt-6.1-sol", repo.values["openai_model_fallback_model"])
}

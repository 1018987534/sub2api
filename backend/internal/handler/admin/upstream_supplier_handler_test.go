package admin

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestManualSupplierURL(t *testing.T) {
	for _, raw := range []string{"javascript:alert(1)", "//example.com", "https://user:password@example.com", "https://example.com#fragment", "https://example.com?token=secret", ""} {
		_, err := supplierURL(raw, false)
		require.Error(t, err, raw)
	}
	got, err := supplierURL(" https://example.com/gateway/// ", false)
	require.NoError(t, err)
	require.Equal(t, "https://example.com/gateway", got)
	got, err = supplierURL("https://example.com/recharge?plan=1", true)
	require.NoError(t, err)
	require.Equal(t, "https://example.com/recharge?plan=1", got)
	got, err = supplierURL("", true)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestManualSupplierAccountUsesStoredURLAndLocalDefaults(t *testing.T) {
	for _, platform := range []string{"openai", "anthropic", "gemini", "grok", "kimi", "zhipu", "deepseek"} {
		t.Run(platform, func(t *testing.T) {
			req := CreateAccountRequest{Platform: platform, Type: "oauth", Credentials: map[string]any{"api_key": " sk-local-fixture ", "base_url": "https://wrong.invalid", "model_mapping": map[string]string{"a": "b"}}, Extra: map[string]any{manualSupplierID: "999", "upstream_session": "must-not-persist"}, GroupIDs: []int64{12}}
			require.NoError(t, prepareSupplierAccount(&req, 7, "https://supplier.invalid"))
			require.Equal(t, "apikey", req.Type)
			require.Equal(t, map[string]any{"api_key": "sk-local-fixture", "base_url": "https://supplier.invalid"}, req.Credentials)
			require.Equal(t, "7", req.Extra[manualSupplierID])
			require.NotContains(t, req.Extra, "upstream_session")
			require.Equal(t, []int64{12}, req.GroupIDs)
			require.NotNil(t, req.ProbeEnabled)
			require.False(t, *req.ProbeEnabled)
			require.NotNil(t, req.GroupSyncEnabled)
			require.False(t, *req.GroupSyncEnabled)
			if platform == "openai" {
				require.Equal(t, true, req.Extra["openai_passthrough"])
			}
			if platform == "anthropic" {
				require.Equal(t, true, req.Extra["anthropic_passthrough"])
			}
		})
	}
	require.Error(t, prepareSupplierAccount(&CreateAccountRequest{Platform: "openai"}, 1, "https://supplier.invalid"))
	require.Error(t, prepareSupplierAccount(&CreateAccountRequest{Platform: "unsupported", Credentials: map[string]any{"api_key": "fixture"}}, 1, "https://supplier.invalid"))
}

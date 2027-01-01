package admin

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestHiddenUserMenuSettingsRoundTripAndPartialWrites(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{service.SettingKeyHiddenUserMenuItems: "[\"lottery\"]"})
	for _, tc := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"site_name": "Menu fixture"}, "[\"lottery\"]"},
		{map[string]any{"hidden_user_menu_items": []string{"lottery", "feedback", "lottery"}}, "[\"feedback\",\"lottery\"]"},
		{map[string]any{"site_name": "Different setting"}, "[\"feedback\",\"lottery\"]"},
		{map[string]any{"hidden_user_menu_items": []string{}}, "[]"},
	} {
		rec := doUpdateSettings(t, h, tc.body, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.JSONEq(t, tc.want, repo.values[service.SettingKeyHiddenUserMenuItems])
		var body struct{ Data map[string]json.RawMessage }
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		require.JSONEq(t, tc.want, string(body.Data[service.SettingKeyHiddenUserMenuItems]))
	}
	for _, value := range []any{[]string{"/lottery"}, []string{"admin/settings"}, []string{"unknown"}, "lottery"} {
		rec := doUpdateSettings(t, h, map[string]any{"hidden_user_menu_items": value}, nil)
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		require.JSONEq(t, "[]", repo.values[service.SettingKeyHiddenUserMenuItems])
	}
}

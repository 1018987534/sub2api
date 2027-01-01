//go:build unit

package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHiddenUserMenuSettingsDefaultsAndValidation(t *testing.T) {
	for _, raw := range []string{"", "null", "{}", "invalid", "[\"admin/settings\"]"} {
		require.Equal(t, []string{}, ParseHiddenUserMenuItems(raw))
	}
	ids, err := NormalizeHiddenUserMenuItems([]string{"lottery", "feedback", "lottery"})
	require.NoError(t, err)
	require.Equal(t, []string{"feedback", "lottery"}, ids)
	ids, err = NormalizeHiddenUserMenuItems([]string{"custom:recharge_main", "custom:backup-1", "custom:recharge_main"})
	require.NoError(t, err)
	require.Equal(t, []string{"custom:backup-1", "custom:recharge_main"}, ids)
	for _, id := range []string{"custom:", "custom:../admin", "custom:/settings", "custom:invalid id", "custom:abc?", "custom:中文"} {
		_, err := NormalizeHiddenUserMenuItems([]string{id})
		require.Error(t, err, id)
	}
	require.Equal(t, []string{"custom:recharge_main", "lottery"}, ParseHiddenUserMenuItems("[\"lottery\",\"custom:recharge_main\"]"))
	for _, id := range []string{"dashboard", "profile", "admin/welfare", "/lottery", "unknown", " lottery"} {
		_, err := NormalizeHiddenUserMenuItems([]string{id})
		require.Error(t, err, id)
	}
	svc := newSettingServiceForPlatformThresholdTest(nil)
	require.Equal(t, []string{}, svc.parseSettings(map[string]string{}).HiddenUserMenuItems)
	settings := svc.parseSettings(map[string]string{SettingKeyHiddenUserMenuItems: "[\"lottery\",\"feedback\"]"})
	updates, err := svc.buildSystemSettingsUpdates(context.Background(), settings)
	require.NoError(t, err)
	require.JSONEq(t, "[\"feedback\",\"lottery\"]", updates[SettingKeyHiddenUserMenuItems])
	settings.HiddenUserMenuItems = []string{"invalid"}
	_, err = svc.buildSystemSettingsUpdates(context.Background(), settings)
	require.Error(t, err)
}
func TestHiddenUserMenuPublicAndInjection(t *testing.T) {
	svc := newSettingServiceForPlatformThresholdTest(map[string]string{SettingKeyHiddenUserMenuItems: "[\"lottery\",\"feedback\"]"})
	public, err := svc.GetPublicSettings(context.Background())
	require.NoError(t, err)
	require.Equal(t, []string{"feedback", "lottery"}, public.HiddenUserMenuItems)
	raw, err := json.Marshal(public)
	require.NoError(t, err)
	require.Contains(t, string(raw), "HiddenUserMenuItems")
	// The browser injection has its own explicit safe projection.
	payload, err := svc.GetPublicSettingsForInjection(context.Background())
	require.NoError(t, err)
	raw, err = json.Marshal(payload)
	require.NoError(t, err)
	require.Contains(t, string(raw), "\"hidden_user_menu_items\":[\"feedback\",\"lottery\"]")
}
func TestWelfareCaptchaReadiness(t *testing.T) {
	svc := newSettingServiceForPlatformThresholdTest(map[string]string{SettingKeyTurnstileEnabled: "true"})
	s := &WelfareService{settings: svc}
	require.False(t, s.CaptchaAvailable(context.Background()), "an enabled flag alone is not a configured captcha")
	repo := svc.settingRepo.(*mockSettingRepo)
	repo.data[SettingKeyTurnstileSiteKey] = "fixture-site-key"
	repo.data[SettingKeyTurnstileSecretKey] = "fixture-secret-key"
	require.True(t, s.CaptchaAvailable(context.Background()))
	repo.data[SettingKeyTencentCaptchaEnabled] = "true"
	require.False(t, s.CaptchaAvailable(context.Background()), "conflicting providers fail closed")
}

func TestWelfareCaptchaFailureAndConcurrentPauseDoNotConsumeCode(t *testing.T) {
	s := welfareFixture(t)
	ctx := context.Background()
	result := welfareBatchFixture(t, s, 2)
	svc := newSettingServiceForPlatformThresholdTest(map[string]string{SettingKeyTurnstileEnabled: "true", SettingKeyTurnstileSiteKey: "fixture-site", SettingKeyTurnstileSecretKey: "fixture-secret"})
	s.settings = svc
	_, err := s.db.Exec("UPDATE welfare_batches SET require_captcha=true WHERE id=$1", result.Batch.ID)
	require.NoError(t, err)
	input := welfareInput(t, s, 2, result.Codes[0].Code, "203.0.113.2", "")
	_, err = s.Claim(ctx, input)
	require.ErrorIs(t, err, ErrWelfareUnavailable)
	called := 0
	input.VerifyCaptcha = func(context.Context) error { called++; return ErrWelfareChallenge }
	_, err = s.Claim(ctx, input)
	require.ErrorIs(t, err, ErrWelfareChallenge)
	require.Equal(t, 1, called)
	input.VerifyCaptcha = func(ctx context.Context) error {
		called++
		_, err := s.SetBatchStatus(ctx, result.Batch.ID, "paused")
		return err
	}
	_, err = s.Claim(ctx, input)
	require.ErrorIs(t, err, ErrWelfareClosed, "captcha callback must run outside batch row lock and claims must recheck after it")
	_, err = s.SetBatchStatus(ctx, result.Batch.ID, "open")
	require.NoError(t, err)
	input.VerifyCaptcha = func(context.Context) error { called++; return nil }
	_, err = s.Claim(ctx, input)
	require.NoError(t, err)
	require.Equal(t, 3, called)
	_, err = s.Claim(ctx, input)
	require.NoError(t, err)
	require.Equal(t, 3, called, "receipt retry must not consume single-use captcha again")
}

package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/releasecontrol"
	"github.com/stretchr/testify/require"
)

type accountErrorQueueStub struct {
	events   []*AccountErrorNotification
	outcomes []string
	retries  []time.Duration
	ackErr   error
}

func (r *accountErrorQueueStub) Claim(context.Context) (*AccountErrorNotification, error) {
	if len(r.events) == 0 {
		return nil, nil
	}
	e := r.events[0]
	r.events = r.events[1:]
	return e, nil
}
func (r *accountErrorQueueStub) Complete(ctx context.Context, _ *AccountErrorNotification, outcome string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	r.outcomes = append(r.outcomes, outcome)
	return r.ackErr
}
func (r *accountErrorQueueStub) Retry(_ context.Context, _ *AccountErrorNotification, d time.Duration) error {
	r.retries = append(r.retries, d)
	return nil
}
func (r *accountErrorQueueStub) PurgeCompleted(context.Context) error { return nil }

type accountErrorSenderStub struct {
	calls int
	err   error
	after func()
}

func (s *accountErrorSenderStub) SendEmail(context.Context, string, string, string) error {
	s.calls++
	if s.after != nil {
		s.after()
	}
	return s.err
}

func TestAccountErrorNotificationDelivery(t *testing.T) {
	for _, mode := range []string{"sent", "disabled", "removed", "smtp_failure", "shutdown_after_accept", "ack_failure"} {
		t.Run(mode, func(t *testing.T) {
			settings := newRuntimeSettingRepoStub()
			ops := &OpsService{settingRepo: settings}
			cfg := &OpsEmailAccountErrorConfig{Enabled: mode != "disabled", Recipients: []string{"owner@example.com"}}
			if mode == "removed" {
				cfg.Recipients = []string{"other@example.com"}
			}
			_, err := ops.UpdateEmailNotificationConfig(context.Background(), &OpsEmailNotificationConfigUpdateRequest{AccountError: cfg})
			require.NoError(t, err)
			q := &accountErrorQueueStub{events: []*AccountErrorNotification{{ID: 1, AccountID: 2, Recipient: "owner@example.com", Attempts: 2}}}
			sender := &accountErrorSenderStub{}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "smtp_failure" {
				sender.err = errors.New("SMTP unavailable")
			}
			if mode == "shutdown_after_accept" {
				sender.after = cancel
			}
			if mode == "ack_failure" {
				q.ackErr = errors.New("lease lost")
			}
			svc := NewAccountErrorNotificationService(q, sender, ops, settings)
			defer svc.Stop()
			err = svc.RunOnce(ctx)
			switch mode {
			case "disabled", "removed":
				require.NoError(t, err)
				require.Zero(t, sender.calls)
				require.Equal(t, []string{"cancelled"}, q.outcomes)
			case "smtp_failure":
				require.NoError(t, err)
				require.Equal(t, []time.Duration{time.Minute}, q.retries)
				require.Empty(t, q.outcomes)
			case "ack_failure":
				require.ErrorContains(t, err, "lease lost")
			default:
				if mode != "shutdown_after_accept" {
					require.NoError(t, err)
				}
				require.Equal(t, 1, sender.calls)
				require.Equal(t, []string{"sent"}, q.outcomes)
			}
		})
	}
}

func TestAccountErrorNotificationSettings(t *testing.T) {
	ctx := context.Background()
	settings := newRuntimeSettingRepoStub()
	settings.values[SettingKeyOpsEmailNotificationConfig] = `{"alert":{"enabled":true,"recipients":["alerts@example.com"]},"report":{"enabled":true,"recipients":["reports@example.com"]}}`
	ops := &OpsService{settingRepo: settings}
	old, err := ops.GetEmailNotificationConfig(ctx)
	require.NoError(t, err)
	require.False(t, old.AccountError.Enabled)
	require.Empty(t, old.AccountError.Recipients)
	updated, err := ops.UpdateEmailNotificationConfig(ctx, &OpsEmailNotificationConfigUpdateRequest{AccountError: &OpsEmailAccountErrorConfig{Enabled: true, Recipients: []string{" Owner@Example.com ", "owner@example.com"}}})
	require.NoError(t, err)
	require.Equal(t, []string{"owner@example.com"}, updated.AccountError.Recipients)
	require.Equal(t, old.Alert, updated.Alert)
	require.Equal(t, old.Report, updated.Report)
	_, err = ops.UpdateEmailNotificationConfig(ctx, &OpsEmailNotificationConfigUpdateRequest{Alert: &old.Alert})
	require.NoError(t, err)
	reloaded, err := ops.GetEmailNotificationConfig(ctx)
	require.NoError(t, err)
	require.Equal(t, updated.AccountError, reloaded.AccountError)
	for _, recipients := range [][]string{nil, {"bad"}, {"Name <owner@example.com>"}, {"owner@example.com\r\nBcc: bad@example.com"}, {"local@localhost"}} {
		_, err := ops.UpdateEmailNotificationConfig(ctx, &OpsEmailNotificationConfigUpdateRequest{AccountError: &OpsEmailAccountErrorConfig{Enabled: true, Recipients: recipients}})
		// nil recipients explicitly preserves the saved addresses.
		if recipients == nil {
			require.NoError(t, err)
		} else {
			require.Error(t, err)
		}
	}
	_, err = ops.UpdateEmailNotificationConfig(ctx, &OpsEmailNotificationConfigUpdateRequest{AccountError: &OpsEmailAccountErrorConfig{Enabled: true, Recipients: []string{}}})
	require.Error(t, err)
	var persisted OpsEmailNotificationConfig
	require.NoError(t, json.Unmarshal([]byte(settings.values[SettingKeyOpsEmailNotificationConfig]), &persisted))
	require.Equal(t, updated.AccountError, persisted.AccountError)
}

func TestAccountErrorNotificationEmailAndRetry(t *testing.T) {
	e := &AccountErrorNotification{AccountID: 42, AccountName: `<img src=x onerror="bad">`, Platform: "openai", OccurredAt: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)}
	subject, body := accountErrorNotificationEmail(e, "小红豆", "https://example.com/admin/accounts")
	require.Contains(t, subject, "#42")
	require.Contains(t, body, "2026-12-17 08:00:00")
	require.NotContains(t, body, "<img")
	require.Contains(t, body, "&lt;img")
	require.Contains(t, body, "https://example.com/admin/accounts")
	require.Equal(t, 30*time.Second, accountErrorRetryDelay(1))
	require.Equal(t, 30*time.Minute, accountErrorRetryDelay(99))
	svc := NewAccountErrorNotificationService(nil, nil, nil, nil)
	svc.Stop()
	svc.Start()
	svc.Stop()
}

func TestAccountErrorNotificationReleaseOwnership(t *testing.T) {
	old := releasecontrol.Default
	defer func() { releasecontrol.Default = old }()
	releasecontrol.Default = releasecontrol.New(true)
	candidate := ProvideAccountErrorNotificationService(nil, nil, nil, nil, &config.Config{})
	defer candidate.Stop()
	require.False(t, candidate.started)
	require.Contains(t, releasecontrol.Default.Status()["deferred_jobs"], "ProvideAccountErrorNotificationService")
	gateway := ProvideAccountErrorNotificationService(nil, nil, nil, nil, &config.Config{InstanceRole: config.InstanceRoleGateway})
	defer gateway.Stop()
	require.False(t, gateway.started)
}

package service

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"
)

type AccountErrorNotification struct {
	ID          int64
	AccountID   int64
	AccountName string
	Platform    string
	Recipient   string
	OccurredAt  time.Time
	Attempts    int
	LeaseToken  string
}

type AccountErrorNotificationRepository interface {
	Claim(context.Context) (*AccountErrorNotification, error)
	Complete(context.Context, *AccountErrorNotification, string) error
	Retry(context.Context, *AccountErrorNotification, time.Duration) error
	PurgeCompleted(context.Context) error
}

type accountErrorEmailSender interface {
	SendEmail(context.Context, string, string, string) error
}

// Only the control owner starts this worker. Database leases additionally keep
// concurrent/restarted workers from sending the same pending delivery together.
type AccountErrorNotificationService struct {
	repo     AccountErrorNotificationRepository
	email    accountErrorEmailSender
	ops      *OpsService
	settings SettingRepository
	ctx      context.Context
	cancel   context.CancelFunc
	mu       sync.Mutex
	started  bool
	stopped  bool
	wg       sync.WaitGroup
}

func NewAccountErrorNotificationService(repo AccountErrorNotificationRepository, email accountErrorEmailSender, ops *OpsService, settings SettingRepository) *AccountErrorNotificationService {
	ctx, cancel := context.WithCancel(context.Background())
	return &AccountErrorNotificationService{repo: repo, email: email, ops: ops, settings: settings, ctx: ctx, cancel: cancel}
}

func (s *AccountErrorNotificationService) RunOnce(ctx context.Context) error {
	if s == nil || s.repo == nil || s.email == nil || s.ops == nil {
		return nil
	}
	for i := 0; i < 25 && ctx.Err() == nil; i++ {
		// Re-read before each delivery: disabling or removing a recipient also
		// cancels their queued mail, including retries from a previous process.
		cfg, err := s.ops.GetEmailNotificationConfig(ctx)
		if err != nil {
			return err
		}
		event, err := s.repo.Claim(ctx)
		if err != nil {
			return err
		}
		if event == nil {
			return s.repo.PurgeCompleted(ctx)
		}
		allowed := false
		for _, recipient := range cfg.AccountError.Recipients {
			if strings.EqualFold(strings.TrimSpace(recipient), event.Recipient) {
				allowed = cfg.AccountError.Enabled
				break
			}
		}
		if !allowed {
			if err := s.repo.Complete(ctx, event, "cancelled"); err != nil {
				return err
			}
			continue
		}
		siteName, siteURL := s.site(ctx)
		subject, body := accountErrorNotificationEmail(event, siteName, siteURL)
		sendErr := s.email.SendEmail(ctx, event.Recipient, subject, body)
		// Persist even if shutdown cancelled ctx just after SMTP accepted mail.
		ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		if sendErr != nil {
			err = s.repo.Retry(ackCtx, event, accountErrorRetryDelay(event.Attempts))
			slog.Warn("account_error_notification_send_failed", "event_id", event.ID, "account_id", event.AccountID, "attempt", event.Attempts)
		} else {
			err = s.repo.Complete(ackCtx, event, "sent")
			if err == nil {
				slog.Info("account_error_notification_sent", "event_id", event.ID, "account_id", event.AccountID)
			}
		}
		cancel()
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}

func accountErrorRetryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if attempt > 7 {
		attempt = 7
	}
	return min(30*time.Second*time.Duration(1<<(attempt-1)), 30*time.Minute)
}

func (s *AccountErrorNotificationService) site(ctx context.Context) (string, string) {
	name := defaultSiteName
	if s.settings == nil {
		return name, ""
	}
	if value, err := s.settings.GetValue(ctx, SettingKeySiteName); err == nil && strings.TrimSpace(value) != "" {
		name = strings.TrimSpace(value)
	}
	for _, key := range []string{SettingKeyFrontendURL, SettingKeyAPIBaseURL} {
		value, err := s.settings.GetValue(ctx, key)
		parsed, parseErr := url.Parse(strings.TrimSpace(value))
		if err == nil && parseErr == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil {
			return name, parsed.Scheme + "://" + parsed.Host + "/admin/accounts"
		}
	}
	return name, ""
}

// Internal administrator email; no credentials, raw errors or account endpoints.
func accountErrorNotificationEmail(event *AccountErrorNotification, siteName, siteURL string) (string, string) {
	beijing := event.OccurredAt.In(time.FixedZone("Asia/Shanghai", 8*60*60)).Format("2006-01-02 15:04:05")
	body := fmt.Sprintf("<h2>账号状态异常提醒</h2><p>有账号从正常变为错误，请及时检查。</p><table><tr><th>账号</th><td>%s（#%d）</td></tr><tr><th>平台</th><td>%s</td></tr><tr><th>状态变化</th><td>正常 → 错误</td></tr><tr><th>发生时间</th><td>%s（北京时间）</td></tr></table><p>详细诊断请在管理员账号页面查看。持续处于错误状态不会重复提醒；恢复正常后再次出错会重新提醒。</p>", html.EscapeString(event.AccountName), event.AccountID, html.EscapeString(event.Platform), beijing)
	if siteURL != "" {
		body += fmt.Sprintf("<p><a href=\"%s\">打开账号管理</a></p>", html.EscapeString(siteURL))
	}
	return fmt.Sprintf("[%s] 账号从正常变为错误（#%d）", siteName, event.AccountID), body
}

func (s *AccountErrorNotificationService) Start() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.stopped {
		return
	}
	s.started = true
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		slog.Info("account_error_notification_worker_started")
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for s.ctx.Err() == nil {
			ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
			if err := s.RunOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
				slog.Warn("account_error_notification_worker_failed", "error", err)
			}
			cancel()
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (s *AccountErrorNotificationService) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.stopped = true
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

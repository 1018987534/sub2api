package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
)

// Availability probes must not clear account errors/cooldowns or rewrite account
// metadata. Only reads are delegated. Keep this separate from manual tests.
type availabilityAccountRepo struct {
	AccountRepository
	account *Account
}

func (r *availabilityAccountRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	if r.account != nil && r.account.ID == id {
		return r.account, nil
	}
	return r.AccountRepository.GetByID(ctx, id)
}
func (*availabilityAccountRepo) Update(context.Context, *Account) error                   { return nil }
func (*availabilityAccountRepo) UpdateExtra(context.Context, int64, map[string]any) error { return nil }
func (*availabilityAccountRepo) SetError(context.Context, int64, string) error            { return nil }
func (*availabilityAccountRepo) ClearError(context.Context, int64) error                  { return nil }
func (*availabilityAccountRepo) SetSchedulable(context.Context, int64, bool) error        { return nil }
func (*availabilityAccountRepo) SetRateLimited(context.Context, int64, time.Time) error   { return nil }
func (*availabilityAccountRepo) SetModelRateLimit(context.Context, int64, string, time.Time, ...string) error {
	return nil
}
func (*availabilityAccountRepo) SetOverloaded(context.Context, int64, time.Time) error { return nil }
func (*availabilityAccountRepo) SetTempUnschedulable(context.Context, int64, time.Time, string) error {
	return nil
}
func (*availabilityAccountRepo) ClearTempUnschedulable(context.Context, int64) error      { return nil }
func (*availabilityAccountRepo) ClearRateLimit(context.Context, int64) error              { return nil }
func (*availabilityAccountRepo) ClearAntigravityQuotaScopes(context.Context, int64) error { return nil }
func (*availabilityAccountRepo) ClearModelRateLimits(context.Context, int64) error        { return nil }
func (*availabilityAccountRepo) ClearModelRateLimit(context.Context, int64, string) error { return nil }

// Track actual network I/O: local setup/config/auth errors are inconclusive, not
// evidence that every upstream account failed. Transport errors after Do count.
type availabilityHTTPUpstream struct {
	HTTPUpstream
	attempts atomic.Int64
}

func (u *availabilityHTTPUpstream) Do(r *http.Request, p string, id int64, n int) (*http.Response, error) {
	u.attempts.Add(1)
	return u.HTTPUpstream.Do(r, p, id, n)
}
func (u *availabilityHTTPUpstream) DoWithTLS(r *http.Request, p string, id int64, n int, fp *tlsfingerprint.Profile) (*http.Response, error) {
	u.attempts.Add(1)
	return u.HTTPUpstream.DoWithTLS(r, p, id, n, fp)
}

// RunAvailabilityProbe reuses native provider/proxy/auth and stream parsing,
// but isolates account writes, rejects synthetic successes and requires content.
func (s *AccountTestService) RunAvailabilityProbe(ctx context.Context, accountID int64, modelID string) (*ScheduledTestResult, error) {
	if s == nil || s.accountRepo == nil || s.httpUpstream == nil {
		return nil, errors.New("availability probe dependencies unavailable")
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if account == nil || account.IsSyntheticUITest() {
		return nil, errors.New("availability probe requires a real account")
	}
	// Deep-copy maps so test response metadata and adaptive protocol selection do
	// not mutate shared repository/cache snapshots.
	data, err := json.Marshal(account)
	if err != nil {
		return nil, err
	}
	var snapshot Account
	if err = json.Unmarshal(data, &snapshot); err != nil {
		return nil, err
	}
	if snapshot.RoutesProtocolByInbound() && snapshot.GetAPIProtocol() == APIProtocolAdaptive {
		snapshot.Credentials["api_protocol"] = APIProtocolChatCompletions
	}
	repo := &availabilityAccountRepo{AccountRepository: s.accountRepo, account: &snapshot}
	upstream := &availabilityHTTPUpstream{HTTPUpstream: s.httpUpstream}
	probe := NewAccountTestService(repo, s.geminiTokenProvider, s.claudeTokenProvider, s.grokTokenProvider, s.antigravityGatewayService, upstream, s.cfg, s.tlsFPProfileService)
	if s.antigravityGatewayService != nil {
		gateway := s.antigravityGatewayService
		probe.antigravityGatewayService = NewAntigravityGatewayService(repo, nil, nil, gateway.tokenProvider, nil, upstream, gateway.settingService, nil)
	}
	probe.settingService = s.settingService
	probe.openaiGatewayService = s.openaiGatewayService
	// Do not automatically create/replace remote agent-identity tasks during a
	// group-only availability check. Existing valid identity credentials still work.
	ctx = markAgentIdentityTaskRecoveryTried(ctx)
	started := time.Now()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = (&http.Request{}).WithContext(ctx)
	c.Set(accountTestBackgroundKey, true)
	testErr := probe.TestAccountConnection(c, accountID, modelID, "Reply only OK.", AccountTestModeDefault)
	if upstream.attempts.Load() == 0 {
		return nil, errors.New("availability probe did not reach an upstream")
	}
	body := recorder.Body.String()
	text, msg := parseTestSSEOutput(body)
	completed := false
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var event TestEvent
		if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event) == nil && event.Type == "test_complete" && event.Success {
			completed = true
		}
	}
	status := "success"
	if testErr != nil || msg != "" || !completed || strings.TrimSpace(text) == "" {
		status = "failed"
		if msg == "" {
			if testErr != nil {
				msg = testErr.Error()
			} else {
				msg = "upstream probe did not complete with text"
			}
		}
	}
	return &ScheduledTestResult{Status: status, ResponseText: text, ErrorMessage: msg, StartedAt: started, FinishedAt: time.Now(), LatencyMs: time.Since(started).Milliseconds()}, nil
}

package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// ---------------------------------------------------------------------------
// Mock
// ---------------------------------------------------------------------------

// mockTempUnscheduler 记录 TempUnscheduleRetryableError 的调用信息。
type mockTempUnscheduler struct {
	calls []tempUnscheduleCall
}

type tempUnscheduleCall struct {
	accountID   int64
	failoverErr *service.UpstreamFailoverError
}

func (m *mockTempUnscheduler) TempUnscheduleRetryableError(_ context.Context, accountID int64, failoverErr *service.UpstreamFailoverError) {
	m.calls = append(m.calls, tempUnscheduleCall{accountID: accountID, failoverErr: failoverErr})
}

func TestSameAccountRetryDelayFor(t *testing.T) {
	capacityErr := &service.UpstreamFailoverError{RequestScopedTransient: true}

	for _, tc := range []struct {
		name       string
		retryCount int
		want       time.Duration
	}{
		{name: "first retry", retryCount: 1, want: 500 * time.Millisecond},
		{name: "second retry", retryCount: 2, want: time.Second},
		{name: "third retry", retryCount: 3, want: 2 * time.Second},
		{name: "fourth retry", retryCount: 4, want: 4 * time.Second},
		{name: "fifth retry", retryCount: 5, want: 8 * time.Second},
		{name: "capped retry", retryCount: 10, want: 8 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, sameAccountRetryDelayFor(capacityErr, tc.retryCount))
		})
	}

	t.Run("non request scoped errors keep fixed delay", func(t *testing.T) {
		require.Equal(t, 500*time.Millisecond, sameAccountRetryDelayFor(&service.UpstreamFailoverError{}, 10))
	})

	t.Run("nil error keeps fixed delay", func(t *testing.T) {
		require.Equal(t, 500*time.Millisecond, sameAccountRetryDelayFor(nil, 10))
	})

	t.Run("explicit oauth delay wins", func(t *testing.T) {
		err := &service.UpstreamFailoverError{SameAccountRetryDelay: 3 * time.Second}
		require.Equal(t, 3*time.Second, sameAccountRetryDelayFor(err, 1))
	})
}

func TestSameAccountRetryAllowedUsesDeadlineInsteadOfPoolCount(t *testing.T) {
	err := &service.UpstreamFailoverError{
		RetryableOnSameAccount:   true,
		SameAccountRetryDeadline: time.Now().Add(time.Minute),
	}
	require.True(t, sameAccountRetryAllowed(err, 100, 0))
	require.True(t, sameAccountRetryAllowed(err, 100, maxSameAccountRetries))
	err.SameAccountRetryDeadline = time.Now().Add(-time.Second)
	require.False(t, sameAccountRetryAllowed(err, 0, 100))
}

func TestSameAccountRetryAllowedRequiresOptInAndDefaultsToCountLimit(t *testing.T) {
	err := &service.UpstreamFailoverError{SameAccountRetryDeadline: time.Now().Add(time.Minute)}
	require.False(t, sameAccountRetryAllowed(err, 0, maxSameAccountRetries))

	err.RetryableOnSameAccount = true
	err.SameAccountRetryDeadline = time.Time{}
	require.True(t, sameAccountRetryAllowed(err, maxSameAccountRetries-1, maxSameAccountRetries))
	require.False(t, sameAccountRetryAllowed(err, maxSameAccountRetries, maxSameAccountRetries))
}

func TestSameAccountRetryAllowedHonorsErrorMaxBeforeDeadline(t *testing.T) {
	err := &service.UpstreamFailoverError{
		RetryableOnSameAccount:   true,
		SameAccountRetryDeadline: time.Now().Add(time.Minute),
		SameAccountRetryMax:      1,
	}
	require.True(t, sameAccountRetryAllowed(err, 0, maxSameAccountRetries))
	require.False(t, sameAccountRetryAllowed(err, 1, maxSameAccountRetries))
	require.False(t, sameAccountRetryAllowed(err, 0, 0), "an explicit zero retry budget remains disabled")
}

func TestSameAccountRetryDeadlineAllows(t *testing.T) {
	require.True(t, sameAccountRetryDeadlineAllows(&service.UpstreamFailoverError{}))
	require.True(t, sameAccountRetryDeadlineAllows(&service.UpstreamFailoverError{
		SameAccountRetryDeadline: time.Now().Add(time.Second),
	}))
	require.False(t, sameAccountRetryDeadlineAllows(&service.UpstreamFailoverError{
		SameAccountRetryDeadline: time.Now().Add(-time.Second),
	}))
}

func TestEffectiveSameAccountRetryLimitHonorsErrorCapAndDisabledAccount(t *testing.T) {
	account := &service.Account{Type: service.AccountTypeAPIKey, Credentials: map[string]any{"pool_mode": true, "pool_mode_retry_count": float64(3)}}
	require.Equal(t, 1, effectiveSameAccountRetryLimit(&service.UpstreamFailoverError{SameAccountRetryMax: 1}, account))
	account.Credentials["pool_mode_retry_count"] = float64(0)
	require.Equal(t, 0, effectiveSameAccountRetryLimit(&service.UpstreamFailoverError{SameAccountRetryMax: 1}, account))
}

// TestSameAccountRetryLogLimitMatchesEnforcedBudget is the #9245 regression:
// an OAuth 429 transient error carries a deadline window, and
// sameAccountRetryAllowed then ignores the pool-mode retry count. Logging that
// count as retry_limit produced lines such as retry_limit=3 retry_count=80,
// which read as a bug in bug reports and made incident triage ambiguous.
func TestSameAccountRetryLogLimitMatchesEnforcedBudget(t *testing.T) {
	t.Run("deadline bound budget reports no count cap", func(t *testing.T) {
		err := &service.UpstreamFailoverError{
			RetryableOnSameAccount:   true,
			SameAccountRetryDeadline: time.Now().Add(2 * time.Minute),
		}
		require.Equal(t, -1, sameAccountRetryLogLimit(err, maxSameAccountRetries))
		// The reported limit must not contradict the enforced budget.
		require.True(t, sameAccountRetryAllowed(err, 80, maxSameAccountRetries))
		require.Greater(t, sameAccountRetryBudgetRemaining(err), time.Minute)
	})

	t.Run("error specific cap is the reported limit", func(t *testing.T) {
		err := &service.UpstreamFailoverError{
			RetryableOnSameAccount:   true,
			SameAccountRetryDeadline: time.Now().Add(time.Minute),
			SameAccountRetryMax:      1,
		}
		require.Equal(t, 1, sameAccountRetryLogLimit(err, maxSameAccountRetries))
		require.False(t, sameAccountRetryAllowed(err, 1, maxSameAccountRetries))
		// Count-bound budgets do not carry a remaining window.
		require.Equal(t, time.Duration(0), sameAccountRetryBudgetRemaining(err))
	})

	t.Run("count bound budget reports the pool limit", func(t *testing.T) {
		err := &service.UpstreamFailoverError{RetryableOnSameAccount: true}
		require.Equal(t, maxSameAccountRetries, sameAccountRetryLogLimit(err, maxSameAccountRetries))
		require.Equal(t, time.Duration(0), sameAccountRetryBudgetRemaining(err))
	})

	t.Run("error cap above the pool limit keeps the pool limit", func(t *testing.T) {
		err := &service.UpstreamFailoverError{RetryableOnSameAccount: true, SameAccountRetryMax: 5}
		require.Equal(t, maxSameAccountRetries, sameAccountRetryLogLimit(err, maxSameAccountRetries))
		require.True(t, sameAccountRetryAllowed(err, maxSameAccountRetries-1, maxSameAccountRetries))
		require.False(t, sameAccountRetryAllowed(err, maxSameAccountRetries, maxSameAccountRetries))
	})

	t.Run("disabled budget stays zero", func(t *testing.T) {
		err := &service.UpstreamFailoverError{RetryableOnSameAccount: true, SameAccountRetryMax: 1}
		require.Equal(t, 0, sameAccountRetryLogLimit(err, 0))
	})

	t.Run("nil error keeps the caller limit", func(t *testing.T) {
		require.Equal(t, maxSameAccountRetries, sameAccountRetryLogLimit(nil, maxSameAccountRetries))
		require.Equal(t, time.Duration(0), sameAccountRetryBudgetRemaining(nil))
	})

	t.Run("elapsed deadline reports no remaining budget", func(t *testing.T) {
		err := &service.UpstreamFailoverError{SameAccountRetryDeadline: time.Now().Add(-time.Second)}
		require.Equal(t, time.Duration(0), sameAccountRetryBudgetRemaining(err))
		require.False(t, sameAccountRetryAllowed(err, 0, maxSameAccountRetries))
	})
}

// TestHandleFailoverErrorLogsEffectiveRetryBudget pins the log wiring itself:
// the failover actor reports a deadline-bound budget as unbounded (-1) and
// carries the remaining window, instead of echoing the pool-mode count (#9245).
func TestHandleFailoverErrorLogsEffectiveRetryBudget(t *testing.T) {
	core, observed := observer.New(zap.WarnLevel)
	ctx := logger.IntoContext(context.Background(), zap.New(core))
	fs := NewFailoverState(3, false)
	err := newTestFailoverErr(429, true, false)
	err.SameAccountRetryDeadline = time.Now().Add(time.Minute)
	require.Equal(t, FailoverContinue, fs.HandleFailoverError(ctx, &mockTempUnscheduler{}, 100, "gemini", 9, err))
	require.Empty(t, observed.FilterMessage("gateway.failover_same_account_retry").All())
	require.Len(t, observed.FilterMessage("gateway.failover_switch_account").All(), 1)
	require.Equal(t, 1, fs.SwitchCount)
}

// ---------------------------------------------------------------------------
// Helper
// ---------------------------------------------------------------------------

func newTestFailoverErr(statusCode int, retryable, forceBilling bool) *service.UpstreamFailoverError {
	return &service.UpstreamFailoverError{
		StatusCode:             statusCode,
		RetryableOnSameAccount: retryable,
		ForceCacheBilling:      forceBilling,
	}
}

// ---------------------------------------------------------------------------
// NewFailoverState 测试
// ---------------------------------------------------------------------------

func TestNewFailoverState(t *testing.T) {
	t.Run("初始化字段正确", func(t *testing.T) {
		fs := NewFailoverState(5, true)
		require.Equal(t, 5, fs.MaxSwitches)
		require.Equal(t, 0, fs.SwitchCount)
		require.NotNil(t, fs.FailedAccountIDs)
		require.Empty(t, fs.FailedAccountIDs)
		require.NotNil(t, fs.SameAccountRetryCount)
		require.Empty(t, fs.SameAccountRetryCount)
		require.Nil(t, fs.LastFailoverErr)
		require.False(t, fs.ForceCacheBilling)
		require.True(t, fs.hasBoundSession)
	})

	t.Run("无绑定会话", func(t *testing.T) {
		fs := NewFailoverState(3, false)
		require.Equal(t, 3, fs.MaxSwitches)
		require.False(t, fs.hasBoundSession)
	})

	t.Run("零最大切换次数", func(t *testing.T) {
		fs := NewFailoverState(0, false)
		require.Equal(t, 0, fs.MaxSwitches)
	})
}

// ---------------------------------------------------------------------------
// sleepWithContext 测试
// ---------------------------------------------------------------------------

func TestSleepWithContext(t *testing.T) {
	t.Run("零时长立即返回true", func(t *testing.T) {
		start := time.Now()
		ok := sleepWithContext(context.Background(), 0)
		require.True(t, ok)
		require.Less(t, time.Since(start), 50*time.Millisecond)
	})

	t.Run("负时长立即返回true", func(t *testing.T) {
		start := time.Now()
		ok := sleepWithContext(context.Background(), -1*time.Second)
		require.True(t, ok)
		require.Less(t, time.Since(start), 50*time.Millisecond)
	})

	t.Run("正常等待后返回true", func(t *testing.T) {
		start := time.Now()
		ok := sleepWithContext(context.Background(), 50*time.Millisecond)
		elapsed := time.Since(start)
		require.True(t, ok)
		require.GreaterOrEqual(t, elapsed, 40*time.Millisecond)
		require.Less(t, elapsed, 500*time.Millisecond)
	})

	t.Run("已取消context立即返回false", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		start := time.Now()
		ok := sleepWithContext(ctx, 5*time.Second)
		require.False(t, ok)
		require.Less(t, time.Since(start), 50*time.Millisecond)
	})

	t.Run("等待期间context取消返回false", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(30 * time.Millisecond)
			cancel()
		}()

		start := time.Now()
		ok := sleepWithContext(ctx, 5*time.Second)
		elapsed := time.Since(start)
		require.False(t, ok)
		require.Less(t, elapsed, 500*time.Millisecond)
	})
}

// ---------------------------------------------------------------------------
// HandleFailoverError — 基本切换流程
// ---------------------------------------------------------------------------

func TestHandleFailoverError_BasicSwitch(t *testing.T) {
	t.Run("显式停止不切换账号且旧错误默认仍切换", func(t *testing.T) {
		mock := &mockTempUnscheduler{}
		fs := NewFailoverState(3, false)
		stopErr := &service.UpstreamFailoverError{
			Stage:             service.GatewayFailureStageAccountAuth,
			Scope:             service.GatewayFailureScopeProvider,
			NextAccountAction: service.NextAccountStop,
		}

		action := fs.HandleFailoverError(context.Background(), mock, 100, service.PlatformGrok, maxSameAccountRetries, stopErr)

		require.Equal(t, FailoverExhausted, action)
		require.Zero(t, fs.SwitchCount)
		require.Empty(t, fs.FailedAccountIDs)
		require.Equal(t, stopErr, fs.LastFailoverErr)

		legacyErr := newTestFailoverErr(http.StatusTooManyRequests, false, false)
		action = fs.HandleFailoverError(context.Background(), mock, 100, service.PlatformGrok, maxSameAccountRetries, legacyErr)

		require.Equal(t, FailoverContinue, action)
		require.Equal(t, 1, fs.SwitchCount)
		require.Contains(t, fs.FailedAccountIDs, int64(100))
	})

	t.Run("已取消的认证失败不改变切换状态", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		mock := &mockTempUnscheduler{}
		fs := NewFailoverState(3, false)
		err := &service.UpstreamFailoverError{
			Stage:             service.GatewayFailureStageAccountAuth,
			Scope:             service.GatewayFailureScopeAccount,
			NextAccountAction: service.NextAccountRetry,
		}

		action := fs.HandleFailoverError(ctx, mock, 101, service.PlatformGrok, maxSameAccountRetries, err)

		require.Equal(t, FailoverCanceled, action)
		require.Zero(t, fs.SwitchCount)
		require.Empty(t, fs.FailedAccountIDs)
		require.Nil(t, fs.LastFailoverErr)
		require.Empty(t, mock.calls)
	})

	t.Run("非重试错误_非Antigravity_直接切换", func(t *testing.T) {
		mock := &mockTempUnscheduler{}
		fs := NewFailoverState(3, false)
		err := newTestFailoverErr(500, false, false)

		action := fs.HandleFailoverError(context.Background(), mock, 100, "openai", maxSameAccountRetries, err)

		require.Equal(t, FailoverContinue, action)
		require.Equal(t, 1, fs.SwitchCount)
		require.Contains(t, fs.FailedAccountIDs, int64(100))
		require.Equal(t, err, fs.LastFailoverErr)
		require.False(t, fs.ForceCacheBilling)
		require.Empty(t, mock.calls, "不应调用 TempUnschedule")
	})

	t.Run("非重试错误_Antigravity_第一次切换无延迟", func(t *testing.T) {
		// switchCount 从 0→1 时，sleepFailoverDelay(ctx, 1) 的延时 = (1-1)*1s = 0
		mock := &mockTempUnscheduler{}
		fs := NewFailoverState(3, false)
		err := newTestFailoverErr(500, false, false)

		start := time.Now()
		action := fs.HandleFailoverError(context.Background(), mock, 100, service.PlatformAntigravity, maxSameAccountRetries, err)
		elapsed := time.Since(start)

		require.Equal(t, FailoverContinue, action)
		require.Equal(t, 1, fs.SwitchCount)
		require.Less(t, elapsed, 200*time.Millisecond, "第一次切换延迟应为 0")
	})

	t.Run("非重试错误_Antigravity_第二次切换有1秒延迟", func(t *testing.T) {
		// switchCount 从 1→2 时，sleepFailoverDelay(ctx, 2) 的延时 = (2-1)*1s = 1s
		mock := &mockTempUnscheduler{}
		fs := NewFailoverState(3, false)
		fs.SwitchCount = 1 // 模拟已切换一次

		err := newTestFailoverErr(500, false, false)
		start := time.Now()
		action := fs.HandleFailoverError(context.Background(), mock, 200, service.PlatformAntigravity, maxSameAccountRetries, err)
		elapsed := time.Since(start)

		require.Equal(t, FailoverContinue, action)
		require.Equal(t, 2, fs.SwitchCount)
		require.GreaterOrEqual(t, elapsed, 800*time.Millisecond, "第二次切换延迟应约 1s")
		require.Less(t, elapsed, 3*time.Second)
	})

	t.Run("连续切换直到耗尽", func(t *testing.T) {
		mock := &mockTempUnscheduler{}
		fs := NewFailoverState(2, false)

		// 第一次切换：0→1
		err1 := newTestFailoverErr(500, false, false)
		action := fs.HandleFailoverError(context.Background(), mock, 100, "openai", maxSameAccountRetries, err1)
		require.Equal(t, FailoverContinue, action)
		require.Equal(t, 1, fs.SwitchCount)

		// 第二次切换：1→2
		err2 := newTestFailoverErr(502, false, false)
		action = fs.HandleFailoverError(context.Background(), mock, 200, "openai", maxSameAccountRetries, err2)
		require.Equal(t, FailoverContinue, action)
		require.Equal(t, 2, fs.SwitchCount)

		// 第三次已耗尽：SwitchCount(2) >= MaxSwitches(2)
		err3 := newTestFailoverErr(503, false, false)
		action = fs.HandleFailoverError(context.Background(), mock, 300, "openai", maxSameAccountRetries, err3)
		require.Equal(t, FailoverExhausted, action)
		require.Equal(t, 2, fs.SwitchCount, "耗尽时不应继续递增")

		// 验证失败账号列表
		require.Len(t, fs.FailedAccountIDs, 3)
		require.Contains(t, fs.FailedAccountIDs, int64(100))
		require.Contains(t, fs.FailedAccountIDs, int64(200))
		require.Contains(t, fs.FailedAccountIDs, int64(300))

		// LastFailoverErr 应为最后一次的错误
		require.Equal(t, err3, fs.LastFailoverErr)
	})

	t.Run("MaxSwitches为0时首次即耗尽", func(t *testing.T) {
		mock := &mockTempUnscheduler{}
		fs := NewFailoverState(0, false)
		err := newTestFailoverErr(500, false, false)

		action := fs.HandleFailoverError(context.Background(), mock, 100, "openai", maxSameAccountRetries, err)
		require.Equal(t, FailoverExhausted, action)
		require.Equal(t, 0, fs.SwitchCount)
		require.Contains(t, fs.FailedAccountIDs, int64(100))
	})
}

// ---------------------------------------------------------------------------
// HandleFailoverError — 缓存计费 (ForceCacheBilling)
// ---------------------------------------------------------------------------

func TestHandleFailoverError_CacheBilling(t *testing.T) {
	for _, bound := range []bool{false, true} {
		fs := NewFailoverState(3, bound)
		fs.SetBoundAccountID(100)
		err := newTestFailoverErr(502, true, false)
		require.Equal(t, FailoverContinue, fs.HandleFailoverError(context.Background(), &mockTempUnscheduler{}, 100, "gemini", 3, err))
		require.False(t, fs.ForceCacheBillingFor(100), "returning to original account uses actual cache usage")
		require.Equal(t, bound, fs.ForceCacheBillingFor(200))
	}
	fs := NewFailoverState(3, false)
	fs.HandleFailoverError(context.Background(), &mockTempUnscheduler{}, 100, "gemini", 3, newTestFailoverErr(502, true, true))
	require.True(t, fs.ForceCacheBillingFor(200))
}

// ---------------------------------------------------------------------------
// ForceCacheBillingFor — 最终服务账号与粘性绑定账号 (#9298)
// ---------------------------------------------------------------------------

func TestFailoverState_ForceCacheBillingFor(t *testing.T) {
	const boundID, otherID = int64(100), int64(200)

	t.Run("切换后回到原绑定账号时不强制缓存计费", func(t *testing.T) {
		mock := &mockTempUnscheduler{}
		fs := NewFailoverState(3, true)
		fs.SetBoundAccountID(boundID)

		// 绑定 A 时先调度到 B，B 返回 429 → 切换回 A。
		err := newTestFailoverErr(http.StatusTooManyRequests, false, false)
		require.Equal(t, FailoverContinue, fs.HandleFailoverError(context.Background(), mock, otherID, "anthropic", maxSameAccountRetries, err))

		require.True(t, fs.ForceCacheBilling)
		require.False(t, fs.ForceCacheBillingFor(boundID), "原绑定账号的上游 usage 已反映真实缓存命中")
	})

	t.Run("原绑定账号失败后由其他账号完成时仍强制缓存计费", func(t *testing.T) {
		mock := &mockTempUnscheduler{}
		fs := NewFailoverState(3, true)
		fs.SetBoundAccountID(boundID)

		err := newTestFailoverErr(500, false, false)
		require.Equal(t, FailoverContinue, fs.HandleFailoverError(context.Background(), mock, boundID, "anthropic", maxSameAccountRetries, err))

		require.True(t, fs.ForceCacheBillingFor(otherID))
	})

	t.Run("显式标记在回到原绑定账号时同样不强制", func(t *testing.T) {
		mock := &mockTempUnscheduler{}
		fs := NewFailoverState(3, true)
		fs.SetBoundAccountID(boundID)

		err := newTestFailoverErr(503, false, true)
		fs.HandleFailoverError(context.Background(), mock, otherID, service.PlatformAntigravity, maxSameAccountRetries, err)

		require.False(t, fs.ForceCacheBillingFor(boundID))
		require.True(t, fs.ForceCacheBillingFor(otherID))
	})

	t.Run("无绑定会话时保持原行为", func(t *testing.T) {
		mock := &mockTempUnscheduler{}
		fs := NewFailoverState(3, false)
		fs.SetBoundAccountID(boundID) // hasBoundSession=false 时忽略

		err := newTestFailoverErr(500, false, true)
		fs.HandleFailoverError(context.Background(), mock, otherID, "openai", maxSameAccountRetries, err)

		require.True(t, fs.ForceCacheBillingFor(boundID))
		require.True(t, fs.ForceCacheBillingFor(otherID))
	})

	t.Run("未记录绑定账号ID时保持原行为", func(t *testing.T) {
		mock := &mockTempUnscheduler{}
		fs := NewFailoverState(3, true)

		err := newTestFailoverErr(500, false, false)
		fs.HandleFailoverError(context.Background(), mock, otherID, "openai", maxSameAccountRetries, err)

		require.True(t, fs.ForceCacheBillingFor(boundID))
	})

	t.Run("未触发强制缓存计费时任何账号都不强制", func(t *testing.T) {
		fs := NewFailoverState(3, true)
		fs.SetBoundAccountID(boundID)

		require.False(t, fs.ForceCacheBillingFor(boundID))
		require.False(t, fs.ForceCacheBillingFor(otherID))
	})
}

// ---------------------------------------------------------------------------
// HandleFailoverError — 同账号重试 (RetryableOnSameAccount)
// ---------------------------------------------------------------------------

func TestHandleFailoverError_SameAccountRetry(t *testing.T) {
	for _, platform := range []string{"openai", "anthropic", "gemini", "grok"} {
		for _, poolLimit := range []int{0, 1, 3, 10} {
			fs := NewFailoverState(5, false)
			mock := &mockTempUnscheduler{}
			for i := 0; i < 5; i++ {
				id := int64(i%2 + 1)
				require.Equal(t, FailoverContinue, fs.HandleFailoverError(context.Background(), mock, id, platform, poolLimit, newTestFailoverErr(502, true, false)))
				require.Equal(t, i+1, fs.SwitchCount)
				require.Contains(t, fs.FailedAccountIDs, id)
			}
			require.Equal(t, FailoverExhausted, fs.HandleFailoverError(context.Background(), mock, 2, platform, poolLimit, newTestFailoverErr(502, true, false)))
			require.Empty(t, fs.SameAccountRetryCount)
			require.Empty(t, mock.calls)
		}
	}
}

// ---------------------------------------------------------------------------
// HandleFailoverError — TempUnschedule 调用验证
// ---------------------------------------------------------------------------

func TestHandleFailoverError_TempUnschedule(t *testing.T) {
	fs := NewFailoverState(3, false)
	mock := &mockTempUnscheduler{}
	for _, id := range []int64{1, 2, 1} {
		require.Equal(t, FailoverContinue, fs.HandleFailoverError(context.Background(), mock, id, "gemini", 1, newTestFailoverErr(502, true, false)))
	}
	require.Empty(t, mock.calls, "ordinary cycle exhaustion must not cool down healthy credentials")
}

// ---------------------------------------------------------------------------
// HandleFailoverError — Context 取消
// ---------------------------------------------------------------------------

func TestHandleFailoverError_ContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fs := NewFailoverState(3, false)
	require.Equal(t, FailoverCanceled, fs.HandleFailoverError(ctx, &mockTempUnscheduler{}, 1, "gemini", 3, newTestFailoverErr(502, true, false)))
	require.Zero(t, fs.SwitchCount)
	require.Empty(t, fs.FailedAccountIDs)
}

// ---------------------------------------------------------------------------
// HandleFailoverError — FailedAccountIDs 跟踪
// ---------------------------------------------------------------------------

func TestHandleFailoverError_FailedAccountIDs(t *testing.T) {
	fs := NewFailoverState(5, false)
	for _, id := range []int64{1, 2} {
		fs.HandleFailoverError(context.Background(), &mockTempUnscheduler{}, id, "gemini", 2, newTestFailoverErr(502, true, false))
	}
	require.Len(t, fs.FailedAccountIDs, 2)
	require.Equal(t, FailoverContinue, fs.HandleSelectionExhausted(context.Background()))
	require.NotContains(t, fs.FailedAccountIDs, int64(1))
	require.Contains(t, fs.FailedAccountIDs, int64(2))
}

// ---------------------------------------------------------------------------
// HandleFailoverError — LastFailoverErr 更新
// ---------------------------------------------------------------------------

func TestHandleFailoverError_LastFailoverErr(t *testing.T) {
	t.Run("每次调用都更新LastFailoverErr", func(t *testing.T) {
		mock := &mockTempUnscheduler{}
		fs := NewFailoverState(3, false)

		err1 := newTestFailoverErr(500, false, false)
		fs.HandleFailoverError(context.Background(), mock, 100, "openai", maxSameAccountRetries, err1)
		require.Equal(t, err1, fs.LastFailoverErr)

		err2 := newTestFailoverErr(502, false, false)
		fs.HandleFailoverError(context.Background(), mock, 200, "openai", maxSameAccountRetries, err2)
		require.Equal(t, err2, fs.LastFailoverErr)
	})

	t.Run("同账号重试时也更新LastFailoverErr", func(t *testing.T) {
		mock := &mockTempUnscheduler{}
		fs := NewFailoverState(3, false)

		err := newTestFailoverErr(400, true, false)
		fs.HandleFailoverError(context.Background(), mock, 100, "openai", maxSameAccountRetries, err)
		require.Equal(t, err, fs.LastFailoverErr)
	})
}

// ---------------------------------------------------------------------------
// HandleFailoverError — 综合集成场景
// ---------------------------------------------------------------------------

func TestHandleFailoverError_IntegrationScenario(t *testing.T) {
	fs := NewFailoverState(5, false)
	ctx := context.Background()
	var trace []int64
	for searches := 0; len(trace) < 6 && searches < 30; searches++ {
		var id int64
		for _, n := range []int64{1, 2} {
			if _, bad := fs.FailedAccountIDs[n]; !bad {
				id = n
				break
			}
		}
		if id == 0 {
			require.Equal(t, FailoverContinue, fs.HandleSelectionExhausted(ctx))
			continue
		}
		trace = append(trace, id)
		action := fs.HandleFailoverError(ctx, &mockTempUnscheduler{}, id, "gemini", 3, newTestFailoverErr(502, true, false))
		if len(trace) < 6 {
			require.Equal(t, FailoverContinue, action)
		} else {
			require.Equal(t, FailoverExhausted, action)
		}
	}
	require.Equal(t, []int64{1, 2, 1, 2, 1, 2}, trace)
}

// ---------------------------------------------------------------------------
// HandleFailoverError — 边界条件
// ---------------------------------------------------------------------------

func TestHandleFailoverError_EdgeCases(t *testing.T) {
	fs := NewFailoverState(0, false)
	require.Equal(t, FailoverExhausted, fs.HandleFailoverError(context.Background(), &mockTempUnscheduler{}, 1, "gemini", 3, newTestFailoverErr(502, true, false)))
	require.Equal(t, FailoverExhausted, NewFailoverState(3, false).HandleFailoverError(context.Background(), &mockTempUnscheduler{}, 1, "gemini", 3, nil))
}

// ---------------------------------------------------------------------------
// HandleSelectionExhausted 测试
// ---------------------------------------------------------------------------

func TestHandleSelectionExhausted(t *testing.T) {
	for _, status := range []int{429, 500, 502, 503, 504} {
		fs := NewFailoverState(3, false)
		fs.HandleFailoverError(context.Background(), &mockTempUnscheduler{}, 1, "gemini", 2, newTestFailoverErr(status, true, false))
		require.Equal(t, FailoverContinue, fs.HandleSelectionExhausted(context.Background(), service.ErrNoAvailableAccounts))
		require.Equal(t, FailoverContinue, fs.HandleSelectionExhausted(context.Background(), service.ErrNoAvailableAccounts))
		require.Empty(t, fs.FailedAccountIDs)
		require.Equal(t, FailoverExhausted, fs.HandleSelectionExhausted(context.Background(), service.ErrNoAvailableAccounts))
	}
	fs := NewFailoverState(3, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.Equal(t, FailoverCanceled, fs.HandleSelectionExhausted(ctx))
	fs.HandleFailoverError(context.Background(), &mockTempUnscheduler{}, 1, "gemini", 2, newTestFailoverErr(502, true, false))
	require.Equal(t, FailoverExhausted, fs.HandleSelectionExhausted(context.Background(), errors.New("repository unavailable")))
}

// ---------------------------------------------------------------------------
// failoverClientGone 测试
// ---------------------------------------------------------------------------

func TestFailoverClientGone(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("活跃请求返回false", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

		require.False(t, failoverClientGone(c))
		require.Equal(t, http.StatusOK, c.Writer.Status(), "不应改动状态码")
	})

	t.Run("客户端已断开_返回true并标记499", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)

		require.True(t, failoverClientGone(c))
		require.Equal(t, statusClientClosedRequest, c.Writer.Status())
	})

	t.Run("响应已提交_不改状态码", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
		c.String(http.StatusOK, "partial")

		require.True(t, failoverClientGone(c))
		require.Equal(t, http.StatusOK, c.Writer.Status(), "已提交的状态码不应被覆盖")
	})

	t.Run("nil安全", func(t *testing.T) {
		require.False(t, failoverClientGone(nil))
	})
}

func TestWSSameAccountRetryRetainsBoundedRequestScopedCapacityRetry(t *testing.T) {
	for _, platform := range []string{service.PlatformOpenAI, service.PlatformGemini, service.PlatformGrok} {
		account := &service.Account{ID: 1, Platform: platform}
		err := &service.UpstreamFailoverError{StatusCode: 429, RetryableOnSameAccount: true, RequestScopedTransient: true, SameAccountRetryDeadline: time.Now().Add(time.Minute)}
		require.False(t, wsSameAccountRetryAllowed(account, err, 0))
		require.False(t, openAISameAccountRetryAllowed(account, err, 0))
	}
}

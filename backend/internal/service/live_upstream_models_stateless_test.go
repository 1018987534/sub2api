package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func seedScheduledModels(a *Account, models ...string) {
	now := time.Now().UTC()
	a.Extra[UpstreamModelSyncSnapshotKey] = UpstreamModelSyncSnapshot{Status: "ok", LastSuccessAt: &now, ModelCount: len(models), ScheduledCatalog: &OpenAIInferenceCatalog{Binding: scheduledModelBinding(a), Models: models}}
}

func TestScheduledModelDirectoryContract(t *testing.T) {
	ctx := context.Background()
	for _, platform := range []string{PlatformOpenAI, PlatformAnthropic, PlatformGemini, PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepseek, PlatformMiniMax} {
		t.Run(platform, func(t *testing.T) {
			a := liveAccount(1, platform, true)
			repo := &liveModelsRepo{accounts: []Account{a}, groups: map[int64]int64{1: 9}}
			calls := 0
			gateway, syncer := liveGateway(repo, func(context.Context, *Account) ([]string, []string, error) {
				calls++
				switch calls {
				case 1:
					return []string{"listed", " listed ", "custom-target", "bad?", "fake-*"}, nil, nil
				case 2:
					return nil, nil, errors.New("private error")
				case 3:
					return nil, nil, nil
				default:
					return []string{"next"}, nil, nil
				}
			})
			defer syncer.Stop()
			gid := int64(9)
			list := func() []string { return gateway.GetAvailableModels(ctx, &gid, platform) }
			require.Equal(t, []string{}, list())
			require.Zero(t, calls)
			require.False(t, a.IsModelSupported("alias"))
			snapshot, err := syncer.Sync(ctx, 1, true)
			require.NoError(t, err)
			require.Equal(t, 2, snapshot.ModelCount)
			require.Equal(t, 5*time.Minute, snapshot.NextSyncAt.Sub(snapshot.LastAttemptAt))
			require.Equal(t, []string{"alias", "custom-target", "listed"}, list())
			require.Equal(t, 1, calls)
			require.Equal(t, 1, repo.writes)
			for range 2 {
				_, err = syncer.Sync(ctx, 1, false)
				require.Error(t, err)
				current, _ := repo.GetByID(ctx, 1)
				require.Equal(t, "failed", modelSyncSnapshot(current).Status)
				require.Equal(t, a.Credentials, current.Credentials)
				require.True(t, current.IsModelSupported("alias"))
				require.True(t, current.IsModelSupported("listed"))
				require.False(t, current.IsModelSupported("LISTED"))
				require.False(t, current.IsModelSupported("unknown"))
				require.False(t, current.IsModelSupported("old"))
				require.False(t, current.IsModelSupported("fake-anything"))
				for _, mutate := range []func(*Account){
					func(a *Account) { a.ID++ },
					func(a *Account) { a.Credentials["api_key"] = "changed" },
					func(a *Account) { a.Credentials["base_url"] = "https://changed.invalid" },
					func(a *Account) { proxy := int64(2); a.ProxyID = &proxy },
					func(a *Account) { a.Credentials["header_override_enabled"] = true },
				} {
					changed := cloneLiveAccount(*current)
					mutate(&changed)
					require.False(t, changed.IsModelSupported("listed"))
					NormalizeAutomaticModelState(&changed)
					require.NotContains(t, changed.Extra, UpstreamModelSyncSnapshotKey)
				}
				NormalizeAutomaticModelState(current)
				require.True(t, current.IsModelSupported("alias"))
			}
			snapshot, err = syncer.Sync(ctx, 1, false)
			require.NoError(t, err)
			require.Equal(t, 1, snapshot.Added)
			require.Equal(t, 2, snapshot.Removed)
			require.Equal(t, []string{"next"}, list())
			require.False(t, repo.accounts[0].IsModelSupported("alias"))
			require.Equal(t, 4, calls)
		})
	}
}

func TestScheduledModelProviderRoutes(t *testing.T) {
	a := liveAccount(1, PlatformDeepseek, true)
	a.Credentials["api_protocol"] = APIProtocolAdaptive
	a.Credentials["model_mapping"] = map[string]any{"deepseek-search": "deepseek-flash", "display-*": "deepseek-flash", "missing": "not-listed"}
	seedScheduledModels(&a, "deepseek-flash")
	require.True(t, a.IsModelSupported("deepseek-flash[1m]"))
	require.True(t, a.IsModelSupported("display-one"))
	require.False(t, a.IsModelSupported("deepseek-search"))
	require.False(t, a.IsModelSupported("missing"))
	require.Equal(t, CompositeClaimWildcard, CompositeAccountClaimStrength(&a, "display-one"))
	require.Equal(t, map[string]string{"deepseek-flash": "deepseek-flash"}, modelListingMapping(&a))
	a.Credentials["api_base_urls"] = map[string]any{APIProtocolResponses: "https://new.invalid"}
	require.False(t, a.IsModelSupported("deepseek-flash"))
	g := liveAccount(2, PlatformGemini, true)
	seedScheduledModels(&g, "gemini-3.1-pro-preview")
	require.True(t, g.IsModelSupported("gemini-3.1-pro-preview-customtools"))
	x := liveAccount(3, PlatformGrok, true)
	seedScheduledModels(&x, "grok-4.7")
	require.True(t, x.IsModelSupported("grok-4.7-latest"))
	require.False(t, supportsOpenAIRequestModelForCapability(&x, "grok-4.7-latest", false, OpenAIEndpointCapabilityChatCompletions))
	seedScheduledModels(&x, "grok-4.7-latest")
	require.False(t, x.IsModelSupported("grok-4.7-latest"))
	c := liveAccount(4, PlatformAnthropic, true)
	seedScheduledModels(&c, "claude-example")
	c.Extra[anthropicAPIKeyAuthSchemeExtraKey] = AnthropicAPIKeyAuthSchemeAuthorizationBearer
	require.False(t, c.IsModelSupported("claude-example"))
	a.Credentials["api_protocol"] = APIProtocolAnthropic
	req, err := (&AccountTestService{cfg: upstreamModelSyncTestConfig()}).buildUpstreamModelsRequest(context.Background(), &a)
	require.NoError(t, err)
	require.Equal(t, "supplier.invalid", req.URL.Host)
}

func TestScheduledDeepSeekAccountSelection(t *testing.T) {
	ctx := context.Background()
	shared := []string{"deepseek-flash", "deepseek-v4.1-flash", "deepseek-v4-pro"}
	versions := []string{"deepseek-v4.1-flash-1017", "deepseek-v4.1-flash-1214", "deepseek-v4-flash"}
	tools := []string{"deepseek-search", "deepseek-fetch", "deepseek-tts", "deepseek-ocr", "deepseek-asr"}
	accounts := []Account{liveAccount(1, PlatformDeepseek, true), liveAccount(2, PlatformDeepseek, true)}
	gid := int64(9)
	for i := range accounts {
		accounts[i].Credentials["api_protocol"] = APIProtocolAdaptive
		accounts[i].Concurrency = 9999
		accounts[i].GroupIDs = []int64{gid}
	}
	seedScheduledModels(&accounts[0], append(shared, versions...)...)
	seedScheduledModels(&accounts[1], append(shared, tools...)...)
	for _, advanced := range []string{"false", "true"} {
		t.Run(advanced, func(t *testing.T) {
			defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
			cache := &schedulerTestGatewayCache{}
			svc := &OpenAIGatewayService{accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}, cache: cache, cfg: &config.Config{}, rateLimitService: newOpenAIAdvancedSchedulerRateLimitService(advanced), concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{})}
			pick := func(m string, sticky, exclude int64) int64 {
				t.Helper()
				cache.sessionBindings = map[string]int64{"sample": sticky}
				excluded := map[int64]struct{}{}
				if exclude != 0 {
					excluded[exclude] = struct{}{}
				}
				result, _, err := svc.SelectAccountWithSchedulerForCapability(ctx, &gid, "", "sample", m, excluded, OpenAIUpstreamTransportHTTPSSE, OpenAIEndpointCapabilityChatCompletions, false, false, false, PlatformDeepseek)
				if err != nil {
					require.Nil(t, result)
					return 0
				}
				require.NotNil(t, result)
				require.NotNil(t, result.Account)
				if result.ReleaseFunc != nil {
					result.ReleaseFunc()
				}
				return result.Account.ID
			}
			for _, m := range shared {
				require.EqualValues(t, 1, pick(m, 2, 2), m)
				require.EqualValues(t, 2, pick(m, 1, 1), m)
			}
			for i, models := range [][]string{versions, tools} {
				id := int64(i + 1)
				for _, m := range models {
					require.Equal(t, id, pick(m, 3-id, 0), m)
					require.Zero(t, pick(m, 3-id, id), "excluding the sole eligible account must not admit the other: "+m)
					require.False(t, CompositeAccountClaimsModel(&accounts[1-i], m))
					require.True(t, CompositeAccountClaimsModel(&accounts[i], m))
				}
			}
			require.Zero(t, pick("deepseek-never-listed", 2, 0))
		})
	}
}

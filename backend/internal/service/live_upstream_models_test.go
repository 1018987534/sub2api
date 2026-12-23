package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	gocache "github.com/patrickmn/go-cache"
	"github.com/stretchr/testify/require"
)

type liveModelsRepo struct {
	AccountRepository
	mu       sync.Mutex
	accounts []Account
	groups   map[int64]int64
	writes   int
	reject   bool
}

func cloneLiveAccount(a Account) Account {
	var result Account
	body, _ := json.Marshal(a)
	_ = json.Unmarshal(body, &result)
	return result
}
func (r *liveModelsRepo) ListSchedulableByGroupID(_ context.Context, groupID int64) ([]Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result := make([]Account, 0)
	for _, a := range r.accounts {
		if r.groups[a.ID] == groupID {
			result = append(result, cloneLiveAccount(a))
		}
	}
	return result, nil
}
func (r *liveModelsRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.accounts {
		if a.ID == id {
			copy := cloneLiveAccount(a)
			return &copy, nil
		}
	}
	return nil, errors.New("missing fixture account")
}
func (r *liveModelsRepo) ListSchedulableByGroupIDAndPlatforms(ctx context.Context, groupID int64, platforms []string) ([]Account, error) {
	accounts, err := r.ListSchedulableByGroupID(ctx, groupID)
	result := make([]Account, 0)
	for _, a := range accounts {
		for _, platform := range platforms {
			if a.Platform == platform {
				result = append(result, a)
				break
			}
		}
	}
	return result, err
}
func (r *liveModelsRepo) ListDueModelSyncAccounts(context.Context, time.Time, int) ([]int64, error) {
	return nil, nil
}
func (r *liveModelsRepo) ListSchedulableByGroupIDAndPlatform(ctx context.Context, groupID int64, platform string) ([]Account, error) {
	return r.ListSchedulableByGroupIDAndPlatforms(ctx, groupID, []string{platform})
}
func (r *liveModelsRepo) ListModelAvailabilityCandidates(ctx context.Context, groupID *int64, platforms []string, _ bool) ([]Account, error) {
	if groupID == nil {
		return nil, nil
	}
	return r.ListSchedulableByGroupIDAndPlatforms(ctx, *groupID, platforms)
}
func (r *liveModelsRepo) ApplyModelSync(_ context.Context, a *Account, mapping map[string]string, snapshot *UpstreamModelSyncSnapshot) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reject {
		return false, nil
	}
	for i := range r.accounts {
		if r.accounts[i].ID == a.ID {
			r.writes++
			if mapping != nil {
				r.accounts[i].Credentials["model_mapping"] = mapping
			}
			r.accounts[i].Extra[UpstreamModelSyncSnapshotKey] = *snapshot
			return true, nil
		}
	}
	return false, nil
}
func liveAccount(id int64, platform string, enabled bool) Account {
	return Account{ID: id, Platform: platform, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"api_key": "fixture-only", "base_url": "https://supplier.invalid", "model_mapping": map[string]any{"old": "old", "alias": "custom-target"}},
		Extra:       map[string]any{UpstreamModelSyncEnabledKey: enabled, "quota_used": float64(123)}}
}
func liveGateway(repo *liveModelsRepo, fetch func(context.Context, *Account) ([]string, []string, error)) (*GatewayService, *AccountModelSyncService) {
	syncer := NewAccountModelSyncService(repo, nil)
	syncer.fetch = fetch
	gateway := &GatewayService{accountRepo: repo, cfg: &config.Config{}, modelsListCache: gocache.New(time.Hour, time.Hour), modelsListCacheTTL: time.Hour}
	gateway.SetAccountModelSyncService(syncer)
	return gateway, syncer
}

func TestLiveUpstreamModelsAllPlatforms(t *testing.T) {
	for _, platform := range []string{PlatformAnthropic, PlatformGemini, PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepseek, PlatformMiniMax} {
		t.Run(platform, func(t *testing.T) {
			repo := &liveModelsRepo{accounts: []Account{liveAccount(1, platform, true)}, groups: map[int64]int64{1: 9}}
			calls := 0
			gateway, syncer := liveGateway(repo, func(context.Context, *Account) ([]string, []string, error) {
				calls++
				return []string{fmt.Sprintf("new-%d", calls), "custom-target"}, nil, nil
			})
			defer syncer.Stop()
			groupID := int64(9)
			gateway.modelsListCache.SetDefault(modelsListCacheKey(&groupID, platform), []string{"cached-old"})
			_, err := syncer.Sync(context.Background(), 1, true)
			require.NoError(t, err)
			first := gateway.GetAvailableModels(context.Background(), &groupID, platform)
			t.Logf("query1 platform=%s models=%v upstream_calls=%d", platform, first, calls)
			require.Equal(t, []string{"alias", "custom-target", "new-1"}, first)
			_, err = syncer.Sync(context.Background(), 1, false)
			require.NoError(t, err)
			second := gateway.GetAvailableModels(context.Background(), &groupID, platform)
			t.Logf("query2 platform=%s models=%v upstream_calls=%d", platform, second, calls)
			require.Equal(t, []string{"alias", "custom-target", "new-2"}, second)
			require.Equal(t, 2, calls)
			a, err := repo.GetByID(context.Background(), 1)
			require.NoError(t, err)
			require.True(t, a.IsModelSupported("new-2"), "listed model must be schedulable")
			require.False(t, a.IsModelSupported("old"), "leftover identity entries cannot authorize dispatch")
			require.False(t, a.IsModelSupported("new-1"))
			require.True(t, a.IsModelSupported("alias"))
			require.Equal(t, "custom-target", a.GetModelMapping()["alias"])
			require.Equal(t, float64(123), a.Extra["quota_used"])
		})
	}
}

func TestLiveUpstreamModelsIsolationAndOptOut(t *testing.T) {
	repo := &liveModelsRepo{accounts: []Account{liveAccount(1, PlatformDeepseek, true), liveAccount(2, PlatformDeepseek, true), liveAccount(3, PlatformGemini, true), liveAccount(4, PlatformDeepseek, false)}, groups: map[int64]int64{1: 9, 2: 10, 3: 9, 4: 9}}
	var fetched []int64
	gateway, syncer := liveGateway(repo, func(_ context.Context, a *Account) ([]string, []string, error) {
		fetched = append(fetched, a.ID)
		return []string{"live"}, nil, nil
	})
	defer syncer.Stop()
	groupID := int64(9)
	_, err := syncer.Sync(context.Background(), 1, true)
	require.NoError(t, err)
	models := gateway.GetAvailableModels(context.Background(), &groupID, PlatformDeepseek)
	require.Equal(t, []string{"alias", "live", "old"}, models)
	require.Equal(t, []int64{1}, fetched, "do not query other groups/platforms or opted-out accounts")
}

func TestLiveUpstreamModelsFirstFailureDoesNotEnableAliases(t *testing.T) {
	for _, mode := range []string{"network", "empty", "invalid", "canceled", "stale-config"} {
		t.Run(mode, func(t *testing.T) {
			repo := &liveModelsRepo{accounts: []Account{liveAccount(1, PlatformDeepseek, true)}, groups: map[int64]int64{1: 9}, reject: mode == "stale-config"}
			calls := 0
			gateway, syncer := liveGateway(repo, func(ctx context.Context, _ *Account) ([]string, []string, error) {
				calls++
				switch mode {
				case "network":
					return nil, nil, errors.New("private response")
				case "empty":
					return nil, nil, nil
				case "invalid":
					return []string{"*", " ", "fake?"}, nil, nil
				case "canceled":
					return nil, nil, context.Canceled
				}
				return []string{"changed"}, nil, nil
			})
			defer syncer.Stop()
			groupID := int64(9)
			_, err := syncer.Sync(context.Background(), 1, true)
			require.Error(t, err)
			got := gateway.GetAvailableModels(context.Background(), &groupID, PlatformDeepseek)
			require.Equal(t, []string{}, got)
			require.Equal(t, 1, calls, "failure still performs a live attempt")
			a, _ := repo.GetByID(context.Background(), 1)
			require.True(t, a.Schedulable)
			require.Equal(t, StatusActive, a.Status)
			require.NotContains(t, modelSyncSnapshot(a).Error, "private")
		})
	}
}

func TestLiveUpstreamModelsGeminiNative(t *testing.T) {
	repo := &liveModelsRepo{accounts: []Account{liveAccount(1, PlatformGemini, true)}, groups: map[int64]int64{1: 9}}
	_, syncer := liveGateway(repo, func(context.Context, *Account) ([]string, []string, error) { return []string{"gemini-live"}, nil, nil })
	defer syncer.Stop()
	_, err := syncer.Sync(context.Background(), 1, true)
	require.NoError(t, err)
	compat := &GeminiMessagesCompatService{accountRepo: repo, cfg: &config.Config{}}
	compat.SetAccountModelSyncService(syncer)
	groupID := int64(9)
	models, err := compat.DeclaredModelIDs(context.Background(), &groupID)
	t.Logf("native Gemini models=%v", models)
	require.NoError(t, err)
	require.Equal(t, []string{"gemini-live"}, models)
}

func TestLiveUpstreamModelsBoundsFanout(t *testing.T) {
	repo := &liveModelsRepo{groups: map[int64]int64{}}
	for id := int64(1); id <= 12; id++ {
		repo.accounts = append(repo.accounts, liveAccount(id, PlatformDeepseek, true))
		repo.groups[id] = 9
	}
	var active, peak, calls atomic.Int32
	gateway, syncer := liveGateway(repo, func(context.Context, *Account) ([]string, []string, error) {
		n := active.Add(1)
		defer active.Add(-1)
		calls.Add(1)
		for old := peak.Load(); n > old; old = peak.Load() {
			if peak.CompareAndSwap(old, n) {
				break
			}
		}
		time.Sleep(time.Millisecond)
		return []string{"live"}, nil, nil
	})
	defer syncer.Stop()
	groupID := int64(9)
	var jobs sync.WaitGroup
	for id := int64(1); id <= 12; id++ {
		jobs.Add(1)
		go func(id int64) {
			defer jobs.Done()
			if _, err := syncer.Sync(context.Background(), id, true); err != nil {
				t.Error(err)
			}
		}(id)
	}
	jobs.Wait()
	require.Equal(t, []string{"live"}, gateway.GetAvailableModels(context.Background(), &groupID, PlatformDeepseek))
	require.EqualValues(t, 12, calls.Load())
	require.LessOrEqual(t, peak.Load(), int32(4))
}

func TestLiveUpstreamModelsRealDiscoveryProtocols(t *testing.T) {
	for _, platform := range []string{PlatformOpenAI, PlatformAnthropic, PlatformGemini, PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepseek, PlatformMiniMax} {
		t.Run(platform, func(t *testing.T) {
			model := "live-model"
			if platform == PlatformGemini {
				model = "gemini-live"
			}
			if platform == PlatformGrok {
				model = "grok-4.7"
			}
			body, _ := json.Marshal(map[string]any{"data": []any{map[string]any{"id": model}}})
			if platform == PlatformGemini {
				body, _ = json.Marshal(map[string]any{"models": []any{map[string]any{"name": "models/" + model}}})
			}
			upstream := &httpUpstreamRecorder{responses: []*http.Response{{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body)))}}}
			repo := &liveModelsRepo{accounts: []Account{liveAccount(1, platform, true)}, groups: map[int64]int64{1: 9}}
			syncer := NewAccountModelSyncService(repo, &AccountTestService{httpUpstream: upstream, cfg: upstreamModelSyncTestConfig()})
			defer syncer.Stop()
			gateway := &GatewayService{accountRepo: repo}
			gateway.SetAccountModelSyncService(syncer)
			groupID := int64(9)
			_, err := syncer.Sync(context.Background(), 1, true)
			require.NoError(t, err)
			models := gateway.GetAvailableModels(context.Background(), &groupID, platform)
			require.Contains(t, models, model)
			require.NotContains(t, models, "old")
			require.Len(t, upstream.requests, 1)
			if platform == PlatformGemini {
				require.Equal(t, "/v1beta/models", upstream.lastReq.URL.Path)
			} else {
				require.Equal(t, "/v1/models", upstream.lastReq.URL.Path)
			}
			t.Logf("platform=%s upstream_path=%s models=%v", platform, upstream.lastReq.URL.Path, models)
		})
	}
}

func TestLiveUpstreamModelsOpenAICodexCatalog(t *testing.T) {
	repo := &liveModelsRepo{accounts: []Account{liveAccount(1, PlatformOpenAI, true)}, groups: map[int64]int64{1: 9}}
	_, syncer := liveGateway(repo, func(context.Context, *Account) ([]string, []string, error) { return []string{"gpt-live"}, nil, nil })
	defer syncer.Stop()
	_, err := syncer.Sync(context.Background(), 1, true)
	require.NoError(t, err)
	openAI := &OpenAIGatewayService{accountRepo: repo}
	manifest, configured, err := openAI.BuildGroupConfiguredCodexModelsManifest(context.Background(), &Group{ID: 9, Platform: PlatformOpenAI}, "")
	require.NoError(t, err)
	require.True(t, configured)
	require.Contains(t, string(manifest.Body), "gpt-live")
	require.NotContains(t, string(manifest.Body), "\"old\"")
}

func TestLiveUpstreamModelsPassthroughDoesNotInventDefaults(t *testing.T) {
	a := liveAccount(1, PlatformOpenAI, true)
	a.Extra["openai_passthrough"] = true
	repo := &liveModelsRepo{accounts: []Account{a}, groups: map[int64]int64{1: 9}}
	gateway, syncer := liveGateway(repo, func(context.Context, *Account) ([]string, []string, error) { return []string{"gpt-live"}, nil, nil })
	defer syncer.Stop()
	_, err := syncer.Sync(context.Background(), 1, true)
	require.NoError(t, err)
	groupID := int64(9)
	require.Equal(t, []string{"gpt-live"}, gateway.GetAvailableModels(context.Background(), &groupID, PlatformOpenAI))
}

func TestLiveUpstreamModelsCancellationDoesNotReturnOldCatalog(t *testing.T) {
	repo := &liveModelsRepo{accounts: []Account{liveAccount(1, PlatformDeepseek, true)}, groups: map[int64]int64{1: 9}}
	var calls atomic.Int32
	gateway, syncer := liveGateway(repo, func(ctx context.Context, _ *Account) ([]string, []string, error) {
		calls.Add(1)
		<-ctx.Done()
		return nil, nil, ctx.Err()
	})
	defer syncer.Stop()
	groupID := int64(9)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := syncer.Sync(ctx, 1, true)
	require.Error(t, err)
	models := gateway.GetAvailableModels(context.Background(), &groupID, PlatformDeepseek)
	require.Equal(t, []string{}, models)
	require.EqualValues(t, 1, calls.Load())
	require.Less(t, time.Since(started), time.Second)
}

func TestLiveUpstreamModelsConcurrentReads(t *testing.T) {
	repo := &liveModelsRepo{accounts: []Account{liveAccount(1, PlatformDeepseek, true)}, groups: map[int64]int64{1: 9}}
	var calls atomic.Int32
	gateway, syncer := liveGateway(repo, func(context.Context, *Account) ([]string, []string, error) {
		calls.Add(1)
		time.Sleep(50 * time.Millisecond)
		return []string{"live"}, nil, nil
	})
	defer syncer.Stop()
	groupID := int64(9)
	_, err := syncer.Sync(context.Background(), 1, true)
	require.NoError(t, err)
	var workers sync.WaitGroup
	start := make(chan struct{})
	results := make(chan []string, 12)
	for range 12 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			results <- gateway.GetAvailableModels(context.Background(), &groupID, PlatformDeepseek)
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	for models := range results {
		require.Equal(t, []string{"live"}, models)
	}
	require.EqualValues(t, 1, calls.Load(), "all readers share one scheduled result")
}

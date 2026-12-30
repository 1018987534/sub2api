package service

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/outputquality"
)

// The real selector runs concurrently while a separate 200 calls/s completed-SSE
// stream exercises the actual bounded collector, JSON classifier and file writer.
// It never contacts a provider, Redis or a production database.
func BenchmarkOutputQualityScheduler(b *testing.B) {
	for _, enabled := range []bool{false, true} {
		name := "off"
		if enabled {
			name = "on"
		}
		b.Run(name, func(b *testing.B) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			var collector *outputquality.Collector
			stop := make(chan struct{})
			var traffic sync.WaitGroup
			if enabled {
				root := b.TempDir()
				if err := os.WriteFile(filepath.Join(root, "control.json"), []byte("{\"enabled\":true}"), 0600); err != nil {
					b.Fatal(err)
				}
				collector = outputquality.Start(root, "bench")
				if collector == nil {
					b.Fatal("collector startup")
				}
				traffic.Add(1)
				go func() {
					defer traffic.Done()
					ticker := time.NewTicker(5 * time.Millisecond)
					defer ticker.Stop()
					payload := []byte("{\"type\":\"response.output_item.done\",\"item\":{\"id\":\"m\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"answer\"}]}}")
					for {
						select {
						case <-ticker.C:
							a := collector.Begin("openai", outputquality.Meta{AccountID: 1, APIKeyID: 2, GroupID: 3, ClientRequestID: "bench", Model: "gpt-test"})
							a.Observe(payload, "response.output_item.done")
							a.Observe(nil, "response.completed")
							a.Finish()
						case <-stop:
							return
						}
					}
				}()
			}
			accounts := make([]Account, 32)
			for i := range accounts {
				accounts[i] = Account{ID: int64(i + 1), Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 8, Priority: i % 5}
			}
			var samples []int64
			var mu sync.Mutex
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				cfg := &config.Config{}
				cfg.Gateway.Scheduling.LoadBatchEnabled = false
				svc := &OpenAIGatewayService{accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}, cache: &schedulerTestGatewayCache{}, cfg: cfg, concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}), outputQuality: collector}
				ctx := context.Background()
				groupID := int64(5)
				n := 0
				local := make([]int64, 0, 1024)
				for pb.Next() {
					var start time.Time
					if n%31 == 0 {
						start = time.Now()
					}
					selection, _, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", "", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
					if err != nil || selection == nil {
						b.Errorf("real selector failed: %v", err)
						return
					}
					if selection.ReleaseFunc != nil {
						selection.ReleaseFunc()
					}
					if !start.IsZero() && len(local) < 8192 {
						local = append(local, time.Since(start).Nanoseconds())
					}
					n++
				}
				mu.Lock()
				samples = append(samples, local...)
				mu.Unlock()
			})
			b.StopTimer()
			close(stop)
			traffic.Wait()
			if collector != nil {
				collector.Close()
			}
			if len(samples) > 0 {
				sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
				b.ReportMetric(float64(samples[(len(samples)-1)*95/100]), "p95-ns")
				b.ReportMetric(float64(samples[(len(samples)-1)*99/100]), "p99-ns")
			}
		})
	}
}

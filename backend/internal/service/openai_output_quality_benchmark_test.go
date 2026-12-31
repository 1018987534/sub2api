package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/outputquality"
	"github.com/gin-gonic/gin"
)

// Exercise the real forwarding reader and terminal classifier, not just the
// scheduler. The fixture includes 100 deltas, 72KB reasoning and a 21KB answer.
// Every enabled request must be collected; a saturated collector invalidates the
// result rather than making an artificially cheap benchmark look successful.
func BenchmarkOutputQualityForwarding(b *testing.B) {
	gin.SetMode(gin.ReleaseMode)
	reasoning := map[string]any{"id": "reasoning", "type": "reasoning", "encrypted_content": strings.Repeat("opaque", 12000)}
	message := whitespacePreambleMessage(strings.Repeat("answer ", 3000))
	message["status"] = "completed"
	var frames strings.Builder
	frames.WriteString(whitespacePreambleFrame("response.created", map[string]any{"response": map[string]any{"id": "response_bench"}}))
	for i := 0; i < 100; i++ {
		frames.WriteString(whitespacePreambleFrame("response.output_text.delta", map[string]any{"delta": "answer"}))
	}
	for _, item := range []any{reasoning, message} {
		frames.WriteString(whitespacePreambleFrame("response.output_item.done", map[string]any{"item": item}))
	}
	frames.WriteString(whitespacePreambleFrame("response.completed", map[string]any{"response": map[string]any{"id": "response_bench", "status": "completed", "output": []any{reasoning, message}, "usage": map[string]any{"input_tokens": 1, "output_tokens": 1}}}))
	stream := frames.String()
	for _, passthrough := range []bool{false, true} {
		route := "native"
		if passthrough {
			route = "passthrough"
		}
		for pair := 0; pair < 3; pair++ {
			for _, enabled := range []bool{false, true} {
				name := "off"
				if enabled {
					name = "on"
				}
				b.Run(fmt.Sprintf("%s/pair%d/%s", route, pair, name), func(b *testing.B) {
					var collector *outputquality.Collector
					root := b.TempDir()
					if enabled {
						if err := os.WriteFile(filepath.Join(root, "control.json"), []byte(`{"enabled":true}`), 0600); err != nil {
							b.Fatal(err)
						}
						collector = outputquality.Start(root, "forward-bench")
						if collector == nil {
							b.Fatal("collector startup")
						}
						defer collector.Close()
					}
					svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}, outputQuality: collector}
					account := &Account{ID: 12, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
					var samples []int64
					b.ReportAllocs()
					b.SetBytes(int64(len(stream)))
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						start := time.Now()
						c, _ := gin.CreateTestContext(httptest.NewRecorder())
						c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(context.WithValue(context.Background(), ctxkey.ClientRequestID, "forward-bench"))
						c.Set("api_key", &APIKey{ID: 3, Group: &Group{ID: 5, Platform: PlatformOpenAI}})
						resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(stream))}
						var err error
						if passthrough {
							_, err = svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, start, "gpt-test", "gpt-test")
						} else {
							_, err = svc.handleStreamingResponse(c.Request.Context(), resp, c, account, start, "gpt-test", "gpt-test")
						}
						if err != nil {
							b.Fatal(err)
						}
						if i%31 == 0 {
							samples = append(samples, time.Since(start).Nanoseconds())
						}
					}
					b.StopTimer()
					sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
					if len(samples) > 0 {
						b.ReportMetric(float64(samples[(len(samples)-1)*95/100]), "p95-ns")
						b.ReportMetric(float64(samples[(len(samples)-1)*99/100]), "p99-ns")
					}
					if collector != nil {
						collector.Close()
						files, _ := filepath.Glob(filepath.Join(root, "health", "*.json"))
						if len(files) != 1 {
							b.Fatal("missing collector health")
						}
						data, err := os.ReadFile(files[0])
						var health struct {
							Dropped, Records int64
							WriteErrors      int64 `json:"write_errors"`
						}
						if err != nil || json.Unmarshal(data, &health) != nil || health.Dropped != 0 || health.WriteErrors != 0 || health.Records != int64(b.N) {
							b.Fatalf("incomplete benchmark collection: %+v, %v", health, err)
						}
						b.ReportMetric(float64(health.Records)*100/float64(b.N), "collected-%")
					}
				})
			}
		}
	}
}

// The real selector runs concurrently while a separate 200 calls/s completed-SSE
// stream exercises the actual bounded collector, JSON classifier and file writer.
// It never contacts a provider, Redis or a production database.
func BenchmarkOutputQualityScheduler(b *testing.B) {
	for pair := 0; pair < 5; pair++ {
		for _, enabled := range []bool{false, true} {
			name := "off"
			if enabled {
				name = "on"
			}
			b.Run(fmt.Sprintf("pair%d/%s", pair, name), func(b *testing.B) {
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
						mixed := []string{string(payload), "{\"item\":{\"type\":\"reasoning\",\"encrypted_content\":\"" + strings.Repeat("opaque", 12000) + "\"}}", "{\"item\":{\"id\":\"long\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"" + strings.Repeat("answer ", 3000) + "\"}]}}"}
						request := 0
						for {
							select {
							case <-ticker.C:
								a := collector.Begin("openai", outputquality.Meta{AccountID: 1, APIKeyID: 2, GroupID: 3, ClientRequestID: "bench", Model: "gpt-test"})
								for token := 0; token < 100; token++ {
									a.ObserveString("", "response.output_text.delta")
								}
								a.ObserveString(mixed[request%len(mixed)], "response.output_item.done")
								request++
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
}

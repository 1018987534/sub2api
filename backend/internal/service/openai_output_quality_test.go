package service

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/outputquality"
	"github.com/gin-gonic/gin"
)

func TestOutputQualityGPTGroupScope(t *testing.T) {
	for _, tt := range []struct {
		platform, name, model string
		accept                bool
	}{
		{PlatformOpenAI, "普通名称", "gpt-test", true},
		{PlatformOpenAI, "GPT组", "other-model", true},
		{PlatformGemini, "GPT组", "gpt-test", false},
		{PlatformAnthropic, "GPT组", "gpt-test", false},
		{"composite", "GPT组", "gpt-test", false},
	} {
		t.Run(tt.platform+tt.model, func(t *testing.T) {
			root := t.TempDir()
			os.WriteFile(filepath.Join(root, "control.json"), []byte(`{"enabled":true}`), 0600)
			collector := outputquality.Start(root, "scope-test")
			defer collector.Close()
			svc := &OpenAIGatewayService{outputQuality: collector}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/responses", nil).WithContext(context.WithValue(context.Background(), ctxkey.ClientRequestID, "scope-request"))
			c.Set("api_key", &APIKey{ID: 3, Group: &Group{ID: 5, Name: tt.name, Platform: tt.platform}})
			a := svc.beginOutputQuality(c, &Account{ID: 12}, tt.model, "")
			a.Observe([]byte(`{"type":"response.output_item.done","item":{"id":"m","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":" "}]}}`), "response.output_item.done")
			a.Observe(nil, "response.completed")
			a.Finish()
			collector.Close()
			files, _ := filepath.Glob(filepath.Join(root, "instances", "*.jsonl"))
			n := 0
			for _, f := range files {
				b, _ := os.ReadFile(f)
				if len(b) > 0 {
					n++
				}
			}
			if (n > 0) != tt.accept {
				t.Fatalf("platform=%s model=%s emitted=%d", tt.platform, tt.model, n)
			}
		})
	}
}

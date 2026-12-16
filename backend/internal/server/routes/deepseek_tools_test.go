package routes

import (
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDeepSeekToolsImplicitModelAllowlist(t *testing.T) {
	for _, tool := range []string{"search", "fetch", "ocr", "tts", "asr"} {
		t.Run(tool, func(t *testing.T) {
			router := newGatewayRoutesTestRouterWithGroup(allowlistGroup(service.PlatformDeepseek, true, "deepseek-flash"))
			req := httptest.NewRequest("POST", "/v1/tools/"+tool, strings.NewReader("{}"))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, 404, w.Code)
			require.Contains(t, w.Body.String(), "not available")
		})
	}
}

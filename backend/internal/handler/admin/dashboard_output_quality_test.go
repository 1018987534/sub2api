package admin

import (
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOutputQualityRequiresAuthenticatedAdministratorRoute(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	h := &DashboardHandler{}
	h.GetOutputQuality(c)
	require.Equal(t, 401, w.Code)
}

// Use Gin's normal writer binding for the authenticated read-only handler.
func TestOutputQualityReturnsUnavailableWithoutQueryingDatabase(t *testing.T) {
	t.Setenv("GATEWAY_OUTPUT_QUALITY_DIRECTORY", t.TempDir())
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/api/v1/admin/dashboard/output-quality", nil)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
	h := &DashboardHandler{} // no DB/service dependency: attempting one would panic
	h.GetOutputQuality(c)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), "gpt_groups")
	require.Contains(t, w.Body.String(), "unavailable")
	require.Contains(t, w.Body.String(), "\"accounts\":[]")
}

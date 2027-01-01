package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type capabilityHandlerRepo struct {
	service.SettingRepository
	value *string
}

func (r *capabilityHandlerRepo) GetValue(context.Context, string) (string, error) {
	if r.value == nil {
		return "", service.ErrSettingNotFound
	}
	return *r.value, nil
}
func (r *capabilityHandlerRepo) GetValuesByPrefixes(context.Context, ...string) (map[string]string, error) {
	return map[string]string{}, nil
}
func (r *capabilityHandlerRepo) CompareAndSetValue(_ context.Context, _ string, before, after *string) (bool, error) {
	if r.value != nil {
		return false, nil
	}
	r.value = after
	return true, nil
}

func TestCapabilityScoreHandlerAuthStrictInputAndRevision(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &capabilityHandlerRepo{}
	h := &AccountHandler{}
	h.SetAccountCapabilityScoreSettings(service.NewSettingService(repo, nil))
	router := func(auth bool) *gin.Engine {
		r := gin.New()
		if auth {
			r.Use(func(c *gin.Context) { c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 7}) })
		}
		r.GET("/scores", h.GetAccountCapabilityScores)
		r.GET("/scores/:date", h.GetAccountCapabilityScoreDay)
		r.PUT("/scores/:date", h.UpdateAccountCapabilityScoreDay)
		return r
	}
	for _, method := range []string{"GET", "PUT"} {
		w := httptest.NewRecorder()
		router(false).ServeHTTP(w, httptest.NewRequest(method, "/scores/2026-12-29", nil))
		require.Equal(t, 401, w.Code)
	}
	r := router(true)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/scores/2026-12-29", nil))
	require.Equal(t, 200, w.Code)
	require.Equal(t, "\"absent\"", w.Header().Get("ETag"))
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("PUT", "/scores/2026-12-29", strings.NewReader("{}")))
	require.Equal(t, 428, w.Code)
	for _, body := range []string{"{} {}", "{\"raw_chat\":\"must not be accepted\"}", "{\"date\":\"2026-12-28\"}"} {
		req := httptest.NewRequest("PUT", "/scores/2026-12-29", strings.NewReader(body))
		req.Header.Set("If-Match", "\"absent\"")
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, 400, w.Code)
	}
	day := service.CapabilityScoreDay{Rubric: service.CapabilityScoreRubric, Date: "2026-12-29"}
	_ = json.Unmarshal([]byte("\"2026-12-29T00:00:00+08:00\""), &day.WindowStart)
	day.WindowEnd = day.WindowStart.Add(20 * time.Hour)
	raw, err := json.Marshal(day)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPut, "/scores/2026-12-29", strings.NewReader(string(raw)))
	req.Header.Set("If-Match", "\"absent\"")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code)
	require.NotEqual(t, "\"absent\"", w.Header().Get("ETag"))
	require.NotNil(t, repo.value)
}

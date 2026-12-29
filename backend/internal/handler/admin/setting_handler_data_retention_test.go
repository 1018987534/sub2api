package admin

import (
	"context"
	"errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"net/http/httptest"
	"strings"
	"testing"
)

type retentionHandlerRepo struct {
	service.SettingRepository
	value             string
	readErr, writeErr error
	writes            int
}

func (r *retentionHandlerRepo) GetValue(context.Context, string) (string, error) {
	if r.readErr != nil {
		return "", r.readErr
	}
	if r.value == "" {
		return "", service.ErrSettingNotFound
	}
	return r.value, nil
}
func (r *retentionHandlerRepo) Set(_ context.Context, key, value string) error {
	if r.writeErr != nil {
		return r.writeErr
	}
	r.value = value
	r.writes++
	return nil
}
func retentionHandlerRequest(repo *retentionHandlerRepo, method, body string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	h := NewSettingHandler(service.NewSettingService(repo, nil), nil, nil, nil, nil, nil, nil)
	router := gin.New()
	router.GET("/settings/data-retention", h.GetDataRetentionSettings)
	router.PUT("/settings/data-retention", h.UpdateDataRetentionSettings)
	req := httptest.NewRequest(method, "/settings/data-retention", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}
func TestDataRetentionHandlerDefaultAndPersistence(t *testing.T) {
	repo := &retentionHandlerRepo{}
	require.Contains(t, retentionHandlerRequest(repo, "GET", "").Body.String(), `"retention_days":30`)
	for _, value := range []string{"7", "30", "46", "1", "3650"} {
		got := retentionHandlerRequest(repo, "PUT", `{"retention_days":`+value+`}`)
		require.Equal(t, 200, got.Code, got.Body.String())
		require.Contains(t, retentionHandlerRequest(repo, "GET", "").Body.String(), `"retention_days":`+value)
	}
}
func TestDataRetentionHandlerRejectsInvalidInput(t *testing.T) {
	for _, body := range []string{`{}`, `null`, `{"retention_days":null}`, `{"retention_days":0}`, `{"retention_days":-1}`, `{"retention_days":3651}`, `{"retention_days":7.5}`, `{"retention_days":"7"}`, `{`} {
		t.Run(body, func(t *testing.T) {
			repo := &retentionHandlerRepo{}
			require.Equal(t, 400, retentionHandlerRequest(repo, "PUT", body).Code)
			require.Zero(t, repo.writes)
		})
	}
}
func TestDataRetentionHandlerStorageFailure(t *testing.T) {
	repo := &retentionHandlerRepo{readErr: errors.New("offline")}
	require.Equal(t, 503, retentionHandlerRequest(repo, "GET", "").Code)
	repo = &retentionHandlerRepo{writeErr: errors.New("offline")}
	require.Equal(t, 503, retentionHandlerRequest(repo, "PUT", `{"retention_days":7}`).Code)
	require.Zero(t, repo.writes)
	repo = &retentionHandlerRepo{value: `{"retention_days":null}`}
	require.Equal(t, 503, retentionHandlerRequest(repo, "GET", "").Code)
}

package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type imageTaskMemoryStore struct {
	task    *ImageTaskRecord
	ttl     time.Duration
	saveErr error
	getErr  error
}

func (s *imageTaskMemoryStore) Save(_ context.Context, task *ImageTaskRecord, ttl time.Duration) error {
	if s.saveErr != nil {
		return s.saveErr
	}
	copy := *task
	s.task = &copy
	s.ttl = ttl
	return nil
}

func (s *imageTaskMemoryStore) CompareAndSwap(ctx context.Context, before, after *ImageTaskRecord, ttl time.Duration) (bool, error) {
	if !reflect.DeepEqual(s.task, before) {
		return false, nil
	}
	if ttl == 0 {
		ttl = s.ttl
	}
	err := s.Save(ctx, after, ttl)
	return err == nil, err
}

func (s *imageTaskMemoryStore) Get(_ context.Context, _ string) (*ImageTaskRecord, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	if s.task == nil {
		return nil, ErrImageTaskNotFound
	}
	copy := *s.task
	return &copy, nil
}

func (s *imageTaskMemoryStore) List(_ context.Context, owner ImageTaskOwner, _ int) ([]*ImageTaskRecord, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	if s.task == nil || s.task.UserID != owner.UserID || s.task.APIKeyID != owner.APIKeyID {
		return []*ImageTaskRecord{}, nil
	}
	copy := *s.task
	return []*ImageTaskRecord{&copy}, nil
}

func (s *imageTaskMemoryStore) Delete(_ context.Context, _ *ImageTaskRecord) error {
	if s.saveErr != nil {
		return s.saveErr
	}
	s.task = nil
	return nil
}

func TestImageTaskServiceLifecycleAndOwnership(t *testing.T) {
	store := &imageTaskMemoryStore{}
	svc := NewImageTaskServiceWithOptions(store, time.Hour, 10*time.Minute)
	owner := ImageTaskOwner{UserID: 7, APIKeyID: 9}

	created, err := svc.Create(context.Background(), owner, ImageTaskMetadata{
		Mode: "edit", Prompt: "change the sky", Size: "1536x1024", Quality: "high", OutputFormat: "webp",
	})
	require.NoError(t, err)
	require.Equal(t, ImageTaskStatusProcessing, created.Status)
	require.Equal(t, created.ID, created.TaskID)
	require.Equal(t, "image.generation.task", created.Object)
	require.Equal(t, time.Hour, store.ttl)
	require.Equal(t, owner.UserID, store.task.UserID)
	require.Equal(t, owner.APIKeyID, store.task.APIKeyID)
	require.Equal(t, "edit", created.Mode)
	require.Equal(t, "change the sky", created.Prompt)
	require.Equal(t, "1536x1024", created.Size)
	require.Equal(t, "high", created.Quality)
	require.Equal(t, "webp", created.OutputFormat)

	_, err = svc.Get(context.Background(), ImageTaskOwner{UserID: 7, APIKeyID: 10}, created.ID)
	require.ErrorIs(t, err, ErrImageTaskNotFound)

	result := json.RawMessage(`{"created":123,"data":[{"url":"https://example.test/image.png"}]}`)
	require.NoError(t, svc.Complete(context.Background(), created.ID, http.StatusOK, result))

	completed, err := svc.Get(context.Background(), owner, created.ID)
	require.NoError(t, err)
	require.Equal(t, ImageTaskStatusCompleted, completed.Status)
	require.Equal(t, http.StatusOK, completed.HTTPStatus)
	require.Equal(t, "https://example.test/image.png", completed.ImageURL)
	require.JSONEq(t, string(result), string(completed.Result))
	require.NotNil(t, completed.CompletedAt)

	listed, err := svc.List(context.Background(), owner, 50)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.Equal(t, completed.ID, listed[0].ID)

	require.NoError(t, svc.Delete(context.Background(), owner, completed.ID))
	_, err = svc.Get(context.Background(), owner, completed.ID)
	require.ErrorIs(t, err, ErrImageTaskNotFound)
}

func TestImageTaskServiceConfiguredResultTTLIsUsedForTerminalRetention(t *testing.T) {
	store := &imageTaskMemoryStore{}
	processingTTL := 2 * time.Hour
	resultTTL := 7 * time.Minute
	svc := NewImageTaskServiceWithResultTTL(store, processingTTL, 10*time.Minute, resultTTL)
	created, err := svc.Create(context.Background(), ImageTaskOwner{UserID: 1, APIKeyID: 2})
	require.NoError(t, err)
	require.Equal(t, processingTTL, store.ttl)

	require.NoError(t, svc.Complete(context.Background(), created.ID, http.StatusOK, json.RawMessage(`{"data":[]}`)))
	require.Equal(t, resultTTL, store.ttl)
	require.InDelta(t, time.Now().Add(resultTTL).Unix(), store.task.ExpiresAt, 2)
}

func TestImageTaskServiceInvalidResultTTLFallsBackWithoutChangingExecutionTimeout(t *testing.T) {
	svc := NewImageTaskServiceWithResultTTL(&imageTaskMemoryStore{}, time.Hour, 10*time.Minute, 0)
	require.Equal(t, defaultImageTaskTTL, svc.resultTTL)
	require.Equal(t, 10*time.Minute, svc.ExecutionTimeout())

	svc = NewImageTaskServiceWithResultTTL(&imageTaskMemoryStore{}, time.Hour, 10*time.Minute, -time.Second)
	require.Equal(t, defaultImageTaskTTL, svc.resultTTL)
}

func TestImageTaskServiceInvalidResultBecomesFailed(t *testing.T) {
	store := &imageTaskMemoryStore{}
	svc := NewImageTaskServiceWithOptions(store, time.Hour, time.Minute)
	created, err := svc.Create(context.Background(), ImageTaskOwner{UserID: 1, APIKeyID: 2})
	require.NoError(t, err)

	require.NoError(t, svc.Complete(context.Background(), created.ID, http.StatusOK, json.RawMessage(`not-json`)))
	got, err := svc.Get(context.Background(), ImageTaskOwner{UserID: 1, APIKeyID: 2}, created.ID)
	require.NoError(t, err)
	require.Equal(t, ImageTaskStatusFailed, got.Status)
	require.Equal(t, http.StatusBadGateway, got.HTTPStatus)
	require.Contains(t, string(got.Error), "non-JSON")
}

func TestImageTaskServiceMapsStoreFailures(t *testing.T) {
	store := &imageTaskMemoryStore{saveErr: errors.New("redis down")}
	svc := NewImageTaskService(store)

	_, err := svc.Create(context.Background(), ImageTaskOwner{UserID: 1, APIKeyID: 2})
	require.ErrorIs(t, err, ErrImageTaskUnavailable)
}

func TestImageTaskServiceDoesNotDeleteProcessingTask(t *testing.T) {
	store := &imageTaskMemoryStore{}
	svc := NewImageTaskServiceWithOptions(store, time.Hour, time.Minute)
	owner := ImageTaskOwner{UserID: 1, APIKeyID: 2}
	created, err := svc.Create(context.Background(), owner)
	require.NoError(t, err)

	require.ErrorIs(t, svc.Delete(context.Background(), owner, created.ID), ErrImageTaskProcessing)
}

func TestImageTaskServiceBrowserMemoryAllowsBoundedRedelivery(t *testing.T) {
	store := &imageTaskMemoryStore{}
	svc := NewImageTaskServiceBrowserMemory(store, time.Hour, time.Minute)
	owner := ImageTaskOwner{UserID: 4, APIKeyID: 5}
	created, err := svc.Create(context.Background(), owner)
	require.NoError(t, err)

	result := json.RawMessage(`{"created":123,"data":[{"url":"data:image/png;base64,aW1hZ2U="}]}`)
	require.NoError(t, svc.Complete(context.Background(), created.ID, http.StatusOK, result))
	require.Empty(t, store.task.Result)
	for _, other := range []ImageTaskOwner{{UserID: 4, APIKeyID: 6}, {UserID: 7, APIKeyID: 5}} {
		_, err := svc.Get(context.Background(), other, created.ID)
		require.ErrorIs(t, err, ErrImageTaskNotFound)
	}
	remote := NewImageTaskServiceBrowserMemory(store, time.Hour, time.Minute)
	_, err = remote.Get(context.Background(), owner, created.ID)
	require.ErrorIs(t, err, ErrImageResultUnavailable)
	meta, err := svc.GetMetadata(context.Background(), owner, created.ID)
	require.NoError(t, err)
	require.Empty(t, meta.Result)

	first, err := svc.Get(context.Background(), owner, created.ID)
	require.NoError(t, err)
	require.JSONEq(t, string(result), string(first.Result))
	require.Equal(t, "data:image/png;base64,aW1hZ2U=", first.ImageURL)

	first.Result[0] = '!'
	deadline := svc.ephemeralResults.entries[created.ID].expires
	require.LessOrEqual(t, time.Until(deadline), 2*time.Minute)
	second, err := svc.Get(context.Background(), owner, created.ID)
	require.NoError(t, err)
	require.JSONEq(t, string(result), string(second.Result))
	require.Equal(t, deadline, svc.ephemeralResults.entries[created.ID].expires)

	listed, err := svc.List(context.Background(), owner, 10)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.Empty(t, listed[0].Result)
	require.NoError(t, svc.Delete(context.Background(), owner, created.ID))
	require.Zero(t, svc.ephemeralResults.used)
}

func TestImageTaskResultBufferBudgetExpiryAndInvalidResponse(t *testing.T) {
	var b imageResultBuffer
	require.True(t, b.put("a", []byte("1234"), time.Hour, 4))
	require.False(t, b.put("b", []byte("x"), time.Hour, 4))
	require.Equal(t, "1234", string(b.get("a", 5*time.Millisecond)))
	require.Eventually(t, func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.used == 0 && len(b.entries) == 0 }, time.Second, time.Millisecond)
	for _, raw := range []string{`{"error":{"message":"no"}}`, `{"data":[]}`, `{"data":[{"url":23}]}`, `{"error":{"message":"no"},"data":[{"url":"x"}]}`} {
		store := &imageTaskMemoryStore{}
		svc := NewImageTaskServiceBrowserMemory(store, time.Hour, time.Minute)
		task, err := svc.Create(context.Background(), ImageTaskOwner{1, 2})
		require.NoError(t, err)
		require.NoError(t, svc.Complete(context.Background(), task.ID, 200, json.RawMessage(raw)))
		require.Equal(t, ImageTaskStatusFailed, store.task.Status)
		require.Empty(t, store.task.Result)
	}
}

func TestProvideImageTaskServiceUsesBrowserMemoryMode(t *testing.T) {
	store := &imageTaskMemoryStore{}
	svc := ProvideImageTaskService(store, nil, nil)
	require.True(t, svc.Enabled())
	created, err := svc.Create(context.Background(), ImageTaskOwner{UserID: 1, APIKeyID: 2})
	require.NoError(t, err)
	require.NoError(t, svc.Complete(context.Background(), created.ID, http.StatusOK, json.RawMessage(`{"data":[{"url":"https://example.test/image.png"}]}`)))
	require.Empty(t, store.task.Result)
}

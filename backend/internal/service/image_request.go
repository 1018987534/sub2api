package service

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

const (
	ImageProcessing  = "processing"
	ImageDelivered   = "completed"
	ImageTimeout     = "timeout"
	ImageUncertain   = "uncertain"
	ImageFailed      = "failed"
	ImageUnavailable = "unavailable"
	imageRecoveryTTL = 5 * time.Minute
	imageFailureTTL  = 30 * time.Second
	imageRetryPrefix = "retry:"
)

// Empty and retry:<failed account IDs> both grant exclusive ownership. All
// other values are state:random_id and do not grant permission to dispatch.
// Never put request bodies, images or upstream error text in this store.
type ImageRequestStore interface {
	ClaimImageRequest(ctx context.Context, key, legacyKey, claim string, ttl time.Duration) (existing string, remaining time.Duration, err error)
	TransitionImageRequest(ctx context.Context, key, claim, next string, ttl time.Duration) (bool, error)
}

type imageRequestJournal struct {
	mu      sync.Mutex
	local   map[string]imageRequestEntry
	results imageResultBuffer
}

type imageRequestEntry struct {
	value   string
	expires time.Time
}

type ImageRequestLease struct {
	journal  *imageRequestJournal
	store    ImageRequestStore
	key, id  string
	ttl      time.Duration
	failed   map[int64]struct{}
	previous imageRequestEntry
}

type ImageRequestReplay struct {
	State, TaskID string
	Remaining     time.Duration
	Body          []byte
}

func (s *OpenAIGatewayService) BeginImageRequest(ctx context.Context, key, legacyKey, taskID string, n int) (*ImageRequestLease, *ImageRequestReplay, error) {
	if key == "" {
		return nil, nil, errors.New("missing image request identity")
	}
	id := taskID
	if id == "" {
		id = uuid.NewString()
	}
	// A four-output request can perform sequential, individually bounded calls.
	ttl := time.Duration(max(1, min(n, 4))) * s.openAIImageDrainTimeout()
	if ttl < defaultImageTaskExecutionTimeout {
		ttl = defaultImageTaskExecutionTimeout
	}
	ttl += time.Minute
	store, _ := s.cache.(ImageRequestStore)
	l := &ImageRequestLease{journal: &s.imageRequests, store: store, key: key, id: id, ttl: ttl, failed: make(map[int64]struct{})}
	start := time.Now()
	var value string
	var remaining time.Duration
	var err error
	if store != nil {
		cacheCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		value, remaining, err = store.ClaimImageRequest(cacheCtx, key, legacyKey, l.claim(), ttl)
	} else {
		value, remaining, err = l.claimLocal()
	}
	if err != nil {
		return nil, nil, err
	}
	if value == "" {
		return l, nil, nil
	}
	if accounts, ok := strings.CutPrefix(value, imageRetryPrefix); ok {
		if err := json.Unmarshal([]byte(accounts), &l.failed); err != nil || len(l.failed) == 0 {
			l.transition(ctx, ImageUncertain+":"+id, imageFailureTTL)
			return nil, nil, errors.New("invalid image account exclusion")
		}
		l.previous = imageRequestEntry{value, start.Add(remaining)}
		return l, nil, nil
	}
	state, priorID, _ := strings.Cut(value, ":")
	r := &ImageRequestReplay{State: state, Remaining: remaining}
	if strings.HasPrefix(priorID, "imgtask_") {
		r.TaskID = priorID
	} else if state == ImageDelivered {
		r.Body = s.imageRequests.results.get(priorID, 0)
		if len(r.Body) == 0 {
			r.State = ImageUnavailable
		}
	}
	return nil, r, nil
}

func (l *ImageRequestLease) claim() string { return ImageProcessing + ":" + l.id }

// Standalone gateways without Redis still serialize identical requests.
func (l *ImageRequestLease) claimLocal() (string, time.Duration, error) {
	j := l.journal
	j.mu.Lock()
	defer j.mu.Unlock()
	now := time.Now()
	if e, ok := j.local[l.key]; ok && now.Before(e.expires) {
		if strings.HasPrefix(e.value, imageRetryPrefix) {
			j.local[l.key] = imageRequestEntry{l.claim(), now.Add(l.ttl)}
		}
		return e.value, e.expires.Sub(now), nil
	}
	if j.local == nil {
		j.local = make(map[string]imageRequestEntry)
	}
	if len(j.local) >= openAIRequestFailoverMaxEntries {
		for k, e := range j.local {
			if !now.Before(e.expires) {
				delete(j.local, k)
			}
		}
		if len(j.local) >= openAIRequestFailoverMaxEntries {
			return "", 0, errors.New("image request journal is full")
		}
	}
	j.local[l.key] = imageRequestEntry{l.claim(), now.Add(l.ttl)}
	return "", 0, nil
}

func (l *ImageRequestLease) transition(ctx context.Context, next string, ttl time.Duration) bool {
	if l.store != nil {
		cacheCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		ok, err := l.store.TransitionImageRequest(cacheCtx, l.key, l.claim(), next, ttl)
		if err != nil {
			logger.L().Warn("image_request.transition_failed", zap.Error(err))
		}
		return ok && err == nil
	}
	j := l.journal
	j.mu.Lock()
	defer j.mu.Unlock()
	if e := j.local[l.key]; e.value != l.claim() || !time.Now().Before(e.expires) {
		return false
	}
	if next == "" {
		delete(j.local, l.key)
	} else {
		j.local[l.key] = imageRequestEntry{next, time.Now().Add(ttl)}
	}
	return true
}

// Renew only when the owner is about to start another bounded upstream attempt.
func (l *ImageRequestLease) Renew(ctx context.Context) bool {
	if ctx.Err() != nil || !l.transition(ctx, l.claim(), l.ttl) {
		return false
	}
	l.previous = imageRequestEntry{}
	return true
}

func (l *ImageRequestLease) ExcludedAccounts() map[int64]struct{} { return maps.Clone(l.failed) }

func (l *ImageRequestLease) ExcludeAccount(id int64) { l.failed[id] = struct{}{} }

func (l *ImageRequestLease) ExclusionRemaining() time.Duration {
	return time.Until(l.previous.expires)
}

func (l *ImageRequestLease) Finish(ctx context.Context, state string, response []byte) {
	ttl := imageRecoveryTTL
	if state == ImageFailed {
		ttl = imageFailureTTL
	}
	if state == ImageUncertain {
		ttl = openAIRequestFailoverTTL
	}
	if state == ImageDelivered && !strings.HasPrefix(l.id, "imgtask_") {
		if !l.journal.results.put(l.id, response, ttl, 128<<20) {
			state = ImageUnavailable
			logger.L().Warn("image_request.recovery_buffer_full")
		}
	}
	next := ""
	if state == ImageFailed && len(l.failed) > 0 && !strings.HasPrefix(l.id, "imgtask_") {
		accounts, _ := json.Marshal(l.failed)
		next = imageRetryPrefix + string(accounts)
	} else if state != "" {
		next = state + ":" + l.id
	} else if left := l.ExclusionRemaining(); left >= time.Millisecond {
		// No dispatch (e.g. the only account was excluded). Restore just the
		// unspent cooldown, not another full window on every retry.
		next, ttl = l.previous.value, left
	}
	if !l.transition(ctx, next, ttl) {
		l.journal.results.remove(l.id)
		logger.L().Warn("image_request.finish_not_applied")
	}
}

package intelligence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
)

type idleReferenceStore struct{ scheduledRunnerStore }

func (*idleReferenceStore) Prune(context.Context) error { return nil }

func TestDubiasRunnerChecksAtStartThenHourlyAndStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := NewRunner(&idleReferenceStore{}, nil, nil)
		var calls atomic.Int32
		var stopped atomic.Bool
		r.refreshReference = func(ctx context.Context) error {
			if calls.Add(1) == 1 {
				return errors.New("offline")
			}
			<-ctx.Done()
			stopped.Store(true)
			return ctx.Err()
		}
		r.Start()
		r.Start()
		synctest.Wait()
		require.EqualValues(t, 1, calls.Load())
		time.Sleep(time.Hour - time.Second)
		synctest.Wait()
		require.EqualValues(t, 1, calls.Load())
		time.Sleep(time.Second)
		synctest.Wait()
		require.EqualValues(t, 2, calls.Load())
		r.Stop()
		require.True(t, stopped.Load())
		time.Sleep(time.Hour)
		require.EqualValues(t, 2, calls.Load())
	})
}

func privateDubiasCache(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CACHE_HOME", root)
	t.Setenv("LocalAppData", root)
	dir, err := dubiasRoot()
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(dir, root+string(os.PathSeparator)))
	return filepath.Join(dir, currentDubiasFile)
}

type versionedFixture struct {
	fixtureDubias
	version string
}

func (f versionedFixture) BuiltAt() string { return f.version }

const testChunk = "shared_detector.bin.0123456789abcdef.0.zst"

type referenceFixture struct {
	bank       dubiasBundle
	compressed []byte
	chunks     int
}

func newReferenceFixture(t *testing.T) *referenceFixture {
	t.Helper()
	data := []byte("local detector fixture")
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	require.NoError(t, err)
	f := &referenceFixture{compressed: enc.EncodeAll(data, nil)}
	enc.Close()
	require.NoError(t, json.Unmarshal(dubiasBank, &f.bank))
	f.bank.Schema = "lmfpd-data-v1"
	f.bank.DetectorSchema = "shared-detector-v2"
	f.bank.BuiltAt = "2026-12-22T07:32:45.044Z"
	f.bank.Models[0].ID = "new-private-class"
	f.bank.Models[0].DisplayName = "private.invalid"
	f.bank.Files = map[string]dubiasFile{detectorFile: {Parts: []string{testChunk}, Bytes: len(f.compressed), SHA: referenceDigest(data)}}
	return f
}

func (f *referenceFixture) fetch(_ context.Context, url string, limit int) ([]byte, error) {
	switch url {
	case dubiasOrigin + "bundle.json":
		return json.Marshal(f.bank)
	case dubiasOrigin + "chunks/" + testChunk:
		f.chunks++
		if limit != len(f.compressed) {
			return nil, errors.New("bad limit")
		}
		return f.compressed, nil
	default:
		return nil, errors.New("unexpected destination")
	}
}

func openReferenceFixture(_ context.Context, dir string) (DubiasScorer, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "unified_bank.json"))
	if err != nil {
		return nil, err
	}
	var b dubiasBankInfo
	if err = json.Unmarshal(raw, &b); err != nil {
		return nil, err
	}
	return versionedFixture{version: b.BuiltAt}, nil
}

func (f *referenceFixture) store() *dubiasStore {
	return &dubiasStore{fetch: f.fetch, open: openReferenceFixture}
}

func seedReference(s *dubiasStore) *dubiasSnapshot {
	old := &dubiasSnapshot{versionedFixture{version: pinnedDubiasBank.BuiltAt}, dubiasDataSHA, pinnedDubiasBank}
	s.active.Store(old)
	return old
}

func TestDubiasRefreshRoundIsolationAndOfflineRestart(t *testing.T) {
	file := privateDubiasCache(t)
	ctx := context.Background()
	f := newReferenceFixture(t)
	s := f.store()
	old := seedReference(s)
	c := DefaultConfig(1)
	c.Model = "real-model"
	n := 0
	r := RunSelectedDubias(ctx, c, func(context.Context, Config, *Record) (string, error) {
		n++
		if n == 1 {
			require.NoError(t, s.refresh(ctx))
		}
		return "1 2 3", nil
	}, s.load, nil)
	require.Equal(t, 3, n)
	require.Equal(t, old.sha, r.Fingerprint.DataSHA256)
	require.Equal(t, old.BuiltAt(), r.Fingerprint.BuiltAt)
	require.Equal(t, "normal", r.Status)
	r.Config = &c
	r.Fingerprint = nil
	require.Equal(t, "2026-12-18T17:45:14.81Z", NewPublicRecordDetail(r).Fingerprint.ReferenceVersion)
	r = RunDubias(ctx, c, func(context.Context, Config, *Record) (string, error) { return "1", nil }, s.load)
	next := DecodeDubias(r.Answer)
	require.Equal(t, f.bank.BuiltAt, next.BuiltAt)
	require.Equal(t, f.bank.Files[detectorFile].SHA, next.DataSHA256)
	require.Equal(t, dubiasRevision, next.SDKRevision)
	require.Contains(t, s.active.Load().bank.ids(), "new-private-class")
	// Dynamic data is not the source of public model labels.
	r.Config = &c
	r.Fingerprint.Analysis.Results[0].Model = "new-private-class"
	r.Fingerprint.Analysis.Results[0].DisplayName = "private.invalid"
	detail := NewPublicRecordDetail(r)
	require.Equal(t, next.BuiltAt, detail.Fingerprint.ReferenceVersion)
	require.Empty(t, detail.Fingerprint.Candidates)
	raw, err := json.Marshal(detail)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "private")
	require.NotContains(t, string(raw), next.DataSHA256)
	require.NoError(t, s.refresh(ctx))
	f.bank.BuiltAt = pinnedDubiasBank.BuiltAt
	require.NoError(t, s.refresh(ctx))
	require.Equal(t, 1, f.chunks, "same/older versions do not fetch chunks")
	require.Equal(t, next.BuiltAt, s.active.Load().BuiltAt())
	info, err := os.Stat(file)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	restart := f.store()
	restart.fetch = func(context.Context, string, int) ([]byte, error) { return nil, errors.New("offline") }
	require.Error(t, restart.refresh(ctx))
	d, err := restart.load(ctx)
	require.NoError(t, err)
	require.Equal(t, next.BuiltAt, d.BuiltAt())
	buf, err := os.ReadFile(file)
	require.NoError(t, err)
	buf[len(buf)-1] ^= 1
	require.NoError(t, os.WriteFile(file, buf, 0600))
	bad := f.store()
	bad.restore()
	require.Nil(t, bad.active.Load())
}

func TestDubiasRefreshRejectsBadUpdateAndKeepsGoodCache(t *testing.T) {
	ctx := context.Background()
	file := privateDubiasCache(t)
	source := newReferenceFixture(t)
	s := source.store()
	require.NoError(t, s.refresh(ctx))
	active := s.active.Load()
	prev, err := os.ReadFile(file)
	require.NoError(t, err)
	for _, name := range []string{"unavailable", "schema", "timestamp", "future", "duplicate", "url", "oversized", "short", "digest", "decompress", "incompatible", "same-time-conflict", "cancel"} {
		t.Run(name, func(t *testing.T) {
			f := newReferenceFixture(t)
			f.bank.BuiltAt = "2026-12-23T00:00:00Z"
			p := f.bank.Files[detectorFile]
			s.open = openReferenceFixture
			s.fetch = f.fetch
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			switch name {
			case "unavailable":
				s.fetch = func(context.Context, string, int) ([]byte, error) { return nil, errors.New("offline") }
			case "schema":
				f.bank.DetectorSchema = "unsupported"
			case "timestamp":
				f.bank.BuiltAt = "invalid"
			case "future":
				f.bank.BuiltAt = "2999-01-01T00:00:00Z"
			case "duplicate":
				f.bank.Models[0].ID = f.bank.Models[1].ID
			case "url":
				p.Parts[0] = "../invalid"
			case "oversized":
				p.Bytes = maxDetector + 1
			case "short":
				p.Bytes++
			case "digest":
				p.SHA = strings.Repeat("0", 64)
			case "decompress":
				f.compressed[0] ^= 1
			case "incompatible":
				s.open = openDubiasSDK
			case "same-time-conflict":
				f.bank.BuiltAt = active.BuiltAt()
				p.SHA = strings.Repeat("0", 64)
			case "cancel":
				cancel()
			}
			f.bank.Files[detectorFile] = p
			require.Error(t, s.refresh(ctx))
			require.Same(t, active, s.active.Load())
			data, err := os.ReadFile(file)
			require.NoError(t, err)
			require.Equal(t, prev, data)
			if name == "url" || name == "schema" || name == "same-time-conflict" {
				require.Zero(t, f.chunks)
			}
		})
	}
}

func TestDubiasFailedSaveKeepsActiveSnapshot(t *testing.T) {
	file := privateDubiasCache(t)
	s := newReferenceFixture(t).store()
	s.restore()
	old := seedReference(s)
	require.NoError(t, os.Mkdir(file, 0700))
	require.Error(t, s.refresh(context.Background()))
	require.Same(t, old, s.active.Load())
	files, err := os.ReadDir(filepath.Dir(file))
	require.NoError(t, err)
	require.Len(t, files, 1)
}

func TestDubiasConcurrentReadsDoNotWaitForDownload(t *testing.T) {
	privateDubiasCache(t)
	ctx := context.Background()
	f := newReferenceFixture(t)
	s := f.store()
	old := seedReference(s)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	s.fetch = func(ctx context.Context, u string, n int) ([]byte, error) {
		if strings.HasSuffix(u, "bundle.json") {
			close(entered)
			<-release
		}
		return f.fetch(ctx, u, n)
	}
	done := make(chan error, 1)
	go func() { done <- s.refresh(ctx) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("missing refresh")
	}
	require.NoError(t, s.refresh(ctx))
	var readers sync.WaitGroup
	for range 12 {
		readers.Go(func() {
			d, e := s.load(ctx)
			if e != nil || d != old {
				t.Error("reader did not keep last good scorer")
			}
		})
	}
	readers.Wait()
	once.Do(func() { close(release) })
	require.NoError(t, <-done)
	require.NotSame(t, old, s.active.Load())
	require.Equal(t, 1, f.chunks)
}

func TestDubiasReferenceNoRedirectOrOverflow(t *testing.T) {
	var redirects atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/target", http.StatusFound)
		case "/target":
			redirects.Add(1)
		default:
			fmt.Fprint(w, "12345")
		}
	}))
	defer server.Close()
	_, err := fetchReference(context.Background(), server.URL+"/redirect", 10)
	require.Error(t, err)
	require.Zero(t, redirects.Load())
	_, err = fetchReference(context.Background(), server.URL, 4)
	require.Error(t, err)
}

func TestDubiasUpdatedPublicNamesStayReviewed(t *testing.T) {
	r := publicDetailFixture()
	r.Fingerprint.BuiltAt = "2026-12-22T07:32:45.044Z"
	results := r.Fingerprint.Analysis.Results
	results[0].Model = "gpt-6.3-astra"
	results[0].DisplayName = results[0].Model
	results[1].Model = mergedDubiasID
	results[1].DisplayName = mergedDubiasID
	f := NewPublicRecordDetail(r).Fingerprint
	require.Len(t, f.Candidates, 1)
	require.Equal(t, "gpt-6.3-astra", f.Candidates[0].DisplayName)
	results[1].DisplayName = mergedDubiasName
	require.Len(t, NewPublicRecordDetail(r).Fingerprint.Candidates, 2)
}

func TestDubiasSplitReferencePrefersDirectID(t *testing.T) {
	a := mergedReferenceFixture()
	a.Results[0].DisplayName = mergedDubiasID
	status, reason := DubiasVerdict(mergedDubiasAlias, a)
	require.Equal(t, "error", status)
	require.Equal(t, "model_not_in_reference", reason)
	a.Results[1].Model = mergedDubiasAlias
	a.Results[0].DisplayName = mergedDubiasName
	status, reason = DubiasVerdict(mergedDubiasAlias, a)
	require.Equal(t, "degraded", status)
	require.Equal(t, "fingerprint_mismatch", reason)
}

// Explicit opt-in. Downloads only the public bank, never invokes an account.
func TestDubiasLatestOfficialBundle(t *testing.T) {
	if os.Getenv("DUBIAS_UPDATE_LIVE") != "1" {
		t.Skip("opt-in official reference check")
	}
	privateDubiasCache(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	s := &dubiasStore{fetch: fetchReference, open: openDubiasSDK}
	require.NoError(t, s.refresh(ctx))
	now := s.active.Load()
	require.NotNil(t, now)
	restored, err := s.readSaved()
	require.NoError(t, err)
	require.Equal(t, now.sha, restored.sha)
	require.Equal(t, now.BuiltAt(), restored.BuiltAt())
	t.Logf("official SDK scoring and offline reload: built_at=%s models=%d sha256=%s", now.BuiltAt(), len(now.bank.Models), now.sha)
}

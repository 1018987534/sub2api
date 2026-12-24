package intelligence

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
	"github.com/klauspost/compress/zstd"
)

const (
	dubiasOrigin = "https://lm.ikale.io/data/"
	detectorFile = "shared_detector.bin"
	maxManifest  = 512 << 10
	maxDetector  = 32 << 20
)

// The detector is data, not code. Never follow redirects or accept a URL
// from the bundle. A new SDK/schema still needs a reviewed application release.
var chunkName = regexp.MustCompile(`^shared_detector[.]bin[.][0-9a-f]{16,64}[.][0-9]{1,3}[.]zst$`)
var referenceHTTP = &http.Client{
	Timeout:       45 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type dubiasBankInfo struct {
	BuiltAt string `json:"built_at"`
	Models  []struct {
		ID          string `json:"id"`
		DisplayName string `json:"display_name"`
	} `json:"models"`
}

var pinnedDubiasBank = func() dubiasBankInfo {
	var b dubiasBankInfo
	if err := json.Unmarshal(dubiasBank, &b); err != nil {
		panic(err)
	}
	return b
}()

func (b dubiasBankInfo) ids() []string {
	ids := make([]string, 0, len(b.Models)+1)
	var merged, direct bool
	for _, m := range b.Models {
		ids = append(ids, m.ID)
		if m.ID == mergedDubiasID && m.DisplayName == mergedDubiasName {
			merged = true
		}
		if m.ID == mergedDubiasAlias {
			direct = true
		}
	}
	if merged && !direct {
		ids = append(ids, mergedDubiasAlias)
	}
	return ids
}

type dubiasFile struct {
	Parts []string `json:"parts"`
	Bytes int      `json:"bytes"`
	SHA   string   `json:"sha256"`
}

type dubiasBundle struct {
	dubiasBankInfo
	Schema         string                `json:"schema"`
	DetectorSchema string                `json:"detector_schema"`
	Files          map[string]dubiasFile `json:"files"`
}

// Every detector, digest and model list is published as one immutable unit.
type dubiasSnapshot struct {
	DubiasScorer
	sha  string
	bank dubiasBankInfo
}

type dubiasStore struct {
	active      atomic.Pointer[dubiasSnapshot]
	restoreOnce sync.Once
	fallbackMu  sync.Mutex
	updateMu    sync.Mutex
	fetch       func(context.Context, string, int) ([]byte, error)
	open        func(context.Context, string) (DubiasScorer, error)
}

var liveDubias = &dubiasStore{fetch: fetchReference, open: openDubiasSDK}

func runDubiasUpdates(ctx context.Context, ticks <-chan time.Time, refresh func(context.Context) error) {
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, 90*time.Second)
		err := refresh(attempt)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("Dubias reference refresh failed; retaining last known good data", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ticks:
			if !ok {
				return
			}
		}
	}
}

func fetchReference(ctx context.Context, url string, limit int) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, errors.New("invalid reference request")
	}
	req.Header.Set("User-Agent", "Dubias-Reference/1.0")
	req.Header.Set("Cache-Control", "no-cache")
	res, err := referenceHTTP.Do(req)
	if err != nil {
		return nil, errors.New("reference request failed")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("reference HTTP %d", res.StatusCode)
	}
	return readBounded(res.Body, limit)
}

func readBounded(r io.Reader, limit int) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil || len(b) == 0 || len(b) > limit {
		return nil, errors.New("invalid reference size or incomplete read")
	}
	return b, nil
}

func referenceDigest(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func parseDubiasBundle(raw []byte) (*dubiasBundle, error) {
	var b dubiasBundle
	if len(raw) > maxManifest || json.Unmarshal(raw, &b) != nil ||
		b.Schema != "lmfpd-data-v1" || b.DetectorSchema != "shared-detector-v2" ||
		len(b.Models) < 2 || len(b.Models) > 2048 {
		return nil, errors.New("unsupported Dubias manifest")
	}
	when, err := time.Parse(time.RFC3339Nano, b.BuiltAt)
	if err != nil || when.After(time.Now().Add(10*time.Minute)) {
		return nil, errors.New("invalid reference timestamp")
	}
	seen := make(map[string]bool, len(b.Models))
	for _, m := range b.Models {
		if strings.TrimSpace(m.ID) == "" || len(m.ID) > 160 || strings.TrimSpace(m.DisplayName) == "" || seen[m.ID] {
			return nil, errors.New("invalid reference model list")
		}
		seen[m.ID] = true
	}
	f := b.Files[detectorFile]
	if digest, e := hex.DecodeString(f.SHA); e != nil || len(digest) != sha256.Size ||
		f.Bytes <= 0 || f.Bytes > maxDetector || len(f.Parts) == 0 || len(f.Parts) > 16 {
		return nil, errors.New("invalid reference file metadata")
	}
	for _, part := range f.Parts {
		if !chunkName.MatchString(part) {
			return nil, errors.New("invalid reference chunk name")
		}
	}
	return &b, nil
}

func (s *dubiasStore) download(ctx context.Context, f dubiasFile) ([]byte, error) {
	var compressed bytes.Buffer
	for _, part := range f.Parts {
		chunk, err := s.fetch(ctx, dubiasOrigin+"chunks/"+part, f.Bytes-compressed.Len())
		if err != nil {
			return nil, err
		}
		compressed.Write(chunk)
	}
	if compressed.Len() != f.Bytes {
		return nil, errors.New("reference size mismatch")
	}
	decoder, err := zstd.NewReader(&compressed, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(maxDetector))
	if err != nil {
		return nil, errors.New("invalid reference compression")
	}
	defer decoder.Close()
	return readBounded(decoder, maxDetector)
}

// Use the existing public conformance case, never user samples or model calls.
// Only the inputs are used; the prediction and probabilities can change.
//
//go:embed testdata/dubias_conformance.json
var referenceChecks []byte

// The SDK checks schema, build time, model IDs/order and response counts. Also
// exercise its scoring path locally before any live check can see the data.
func openDubiasSDK(ctx context.Context, dir string) (scorer DubiasScorer, err error) {
	defer func() {
		if recover() != nil {
			scorer = nil
			err = errors.New("invalid reference data")
		}
	}()
	d, err := lmfpd.Load(ctx, lmfpd.LoadOptions{Sources: []string{dir}})
	if err != nil {
		return nil, errors.New("reference incompatible with SDK")
	}
	var suite struct {
		Cases []struct{ Outputs []lmfpd.Output }
	}
	if json.Unmarshal(referenceChecks, &suite) != nil || len(suite.Cases) == 0 {
		return nil, errors.New("missing reference check inputs")
	}
	a, err := d.Analyze(suite.Cases[0].Outputs, true)
	if err != nil || a == nil || a.Decision != "scored" || a.UsedOutputs != 3 ||
		a.ProbabilityStatus != "reference_calibrated" || a.ProbabilityScope == nil || *a.ProbabilityScope != "reference-closed-set" ||
		a.Probability == nil || publicProbability(*a.Probability) == nil {
		return nil, errors.New("reference failed local scoring check")
	}
	return d, nil
}

func dubiasRoot() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "sub2api", "dubias")
	return dir, os.MkdirAll(dir, 0700)
}

func saveDubias(path string, parts ...[]byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	for _, p := range parts {
		if _, err = tmp.Write(p); err != nil {
			tmp.Close()
			return err
		}
	}
	err = tmp.Sync()
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), path)
}

// Preserve existing installations' pinned cache as a last resort. The fallback
// is independent of, and never overwrites, a successfully refreshed snapshot.
func loadPinnedDubias(ctx context.Context) (*dubiasSnapshot, error) {
	root, err := dubiasRoot()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, dubiasDataSHA)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, detectorFile)
	data, err := os.ReadFile(path)
	if err != nil || referenceDigest(data) != dubiasDataSHA {
		data, err = fetchReference(ctx, dubiasDataURL, 16<<20)
		if err != nil || referenceDigest(data) != dubiasDataSHA {
			return nil, errors.New("pinned reference unavailable")
		}
		if err = saveDubias(path, data); err != nil {
			return nil, err
		}
	}
	if err = saveDubias(filepath.Join(dir, "unified_bank.json"), dubiasBank); err != nil {
		return nil, err
	}
	d, err := openDubiasSDK(ctx, dir)
	if err != nil {
		return nil, err
	}
	return &dubiasSnapshot{d, dubiasDataSHA, pinnedDubiasBank}, nil
}

func (s *dubiasStore) load(ctx context.Context) (DubiasScorer, error) {
	s.restore()
	if ref := s.active.Load(); ref != nil {
		return ref, nil
	}
	s.fallbackMu.Lock()
	defer s.fallbackMu.Unlock()
	if ref := s.active.Load(); ref != nil {
		return ref, nil
	}
	ref, err := loadPinnedDubias(ctx)
	if err == nil {
		s.active.CompareAndSwap(nil, ref)
	}
	if current := s.active.Load(); current != nil {
		return current, nil
	}
	return nil, err
}

// One atomic file, in the SDK's cache layout: u32 manifest length, original
// manifest (including counts), uncompressed detector. Recheck on every boot.
const currentDubiasFile = "verified.bin"

func (s *dubiasStore) restore() {
	s.restoreOnce.Do(func() {
		snapshot, err := s.readSaved()
		if err == nil {
			s.active.Store(snapshot)
		} else if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("ignored invalid Dubias cache", "error", err)
		}
	})
}

func (s *dubiasStore) readSaved() (*dubiasSnapshot, error) {
	root, err := dubiasRoot()
	if err != nil {
		return nil, err
	}
	f, err := os.Open(filepath.Join(root, currentDubiasFile))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var n uint32
	if binary.Read(f, binary.LittleEndian, &n) != nil || n == 0 || n > maxManifest {
		return nil, errors.New("invalid saved manifest size")
	}
	raw := make([]byte, n)
	if _, err = io.ReadFull(f, raw); err != nil {
		return nil, err
	}
	b, err := parseDubiasBundle(raw)
	if err != nil {
		return nil, err
	}
	if !newerDubias(b.BuiltAt, pinnedDubiasBank.BuiltAt) {
		return nil, errors.New("outdated saved reference")
	}
	data, err := readBounded(f, maxDetector)
	if err != nil {
		return nil, err
	}
	return s.verify(context.Background(), root, b, raw, data)
}

func newerDubias(next, old string) bool {
	a, _ := time.Parse(time.RFC3339Nano, next)
	b, _ := time.Parse(time.RFC3339Nano, old)
	return a.After(b)
}

func (s *dubiasStore) verify(ctx context.Context, root string, b *dubiasBundle, raw, data []byte) (*dubiasSnapshot, error) {
	sha := b.Files[detectorFile].SHA
	if len(data) > maxDetector || referenceDigest(data) != sha {
		return nil, errors.New("reference digest mismatch")
	}
	dir, err := os.MkdirTemp(root, ".verify-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err = os.WriteFile(filepath.Join(dir, "unified_bank.json"), raw, 0600); err != nil {
		return nil, err
	}
	if err = os.WriteFile(filepath.Join(dir, detectorFile), data, 0600); err != nil {
		return nil, err
	}
	d, err := s.open(ctx, dir)
	if err != nil {
		return nil, err
	}
	if d.BuiltAt() != b.BuiltAt {
		return nil, errors.New("reference build time mismatch")
	}
	return &dubiasSnapshot{d, sha, b.dubiasBankInfo}, nil
}

func (s *dubiasStore) refresh(ctx context.Context) error {
	if !s.updateMu.TryLock() {
		return nil
	}
	defer s.updateMu.Unlock()
	s.restore()
	raw, err := s.fetch(ctx, dubiasOrigin+"bundle.json", maxManifest)
	if err != nil {
		return err
	}
	b, err := parseDubiasBundle(raw)
	if err != nil {
		return err
	}
	version, digest := pinnedDubiasBank.BuiltAt, dubiasDataSHA
	if current := s.active.Load(); current != nil {
		version, digest = current.BuiltAt(), current.sha
	}
	f := b.Files[detectorFile]
	if !newerDubias(b.BuiltAt, version) {
		if !newerDubias(version, b.BuiltAt) && f.SHA != digest {
			return errors.New("reference digest changed without a newer version")
		}
		return nil
	}
	root, err := dubiasRoot()
	if err != nil {
		return err
	}
	data, err := s.download(ctx, f)
	if err != nil {
		return err
	}
	candidate, err := s.verify(ctx, root, b, raw, data)
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	header := binary.LittleEndian.AppendUint32(nil, uint32(len(raw)))
	if err = saveDubias(filepath.Join(root, currentDubiasFile), header, raw, data); err != nil {
		return err
	}
	s.active.Store(candidate)
	slog.Info("Dubias reference updated", "built_at", b.BuiltAt, "models", len(b.Models))
	return nil
}

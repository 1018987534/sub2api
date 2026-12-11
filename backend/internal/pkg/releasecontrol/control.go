package releasecontrol

// Package releasecontrol separates serving traffic from owning control jobs.
// A candidate must be explicitly promoted over its private Unix socket after
// the previous owner has drained and stopped. It never acquires ownership itself.
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Registry struct {
	mu        sync.Mutex
	promoteMu sync.Mutex
	passive   bool
	promoted  bool
	jobs      []func()
	names     []string
	before    []func(context.Context) error
	prepared  bool
	activate  func() error
}

func New(passive bool) *Registry { return &Registry{passive: passive} }

var Default = New(false)

func ConfigureFromEnv() error {
	mode := os.Getenv("SUB2API_RELEASE_MODE")
	if mode != "" && mode != "candidate" {
		return errors.New("invalid SUB2API_RELEASE_MODE")
	}
	if mode == "candidate" && os.Getenv("SUB2API_RELEASE_SOCKET") == "" {
		return errors.New("candidate requires a private SUB2API_RELEASE_SOCKET")
	}
	Default = New(mode == "candidate")
	if mode == "candidate" {
		marker := os.Getenv("SUB2API_RELEASE_ACTIVE_FILE")
		revision := os.Getenv("SUB2API_RELEASE_REVISION")
		if !filepath.IsAbs(marker) || len(revision) != 40 {
			return errors.New("candidate requires persistent active file and exact revision")
		}
		if data, err := os.ReadFile(marker); err == nil {
			if string(data) != revision {
				return errors.New("release active file revision mismatch")
			}
			Default = New(false)
			Default.promoted = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		Default.activate = func() error {
			tmp := marker + ".tmp"
			f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
			if err != nil {
				return err
			}
			if _, err = f.WriteString(revision); err == nil {
				err = f.Sync()
			}
			closeErr := f.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
			if err = os.Rename(tmp, marker); err != nil {
				return err
			}
			dir, err := os.Open(filepath.Dir(marker))
			if err != nil {
				return err
			}
			defer dir.Close()
			return dir.Sync()
		}
	}
	return nil
}
func Overlap() bool   { return os.Getenv("SUB2API_RELEASE_MODE") == "candidate" }
func Candidate() bool { return Default.Passive() }
func TagResponses(next http.Handler, revision string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Sub2API-Release", revision)
		next.ServeHTTP(w, r)
	})
}
func (r *Registry) Passive() bool  { r.mu.Lock(); defer r.mu.Unlock(); return r.passive }
func Start(name string, fn func()) { Default.Start(name, fn) }
func (r *Registry) Start(name string, fn func()) {
	r.mu.Lock()
	if r.passive {
		r.jobs = append(r.jobs, fn)
		r.names = append(r.names, name)
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	fn()
}
func BeforePromote(fn func(context.Context) error) {
	Default.mu.Lock()
	defer Default.mu.Unlock()
	Default.before = append(Default.before, fn)
}
func (r *Registry) Status() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return map[string]any{"passive": r.passive, "promoted": r.promoted, "prepared": r.prepared, "deferred_jobs": append([]string{}, r.names...)}
}
func (r *Registry) prepare(ctx context.Context) error {
	r.mu.Lock()
	if r.prepared {
		r.mu.Unlock()
		return nil
	}
	checks := append([]func(context.Context) error{}, r.before...)
	r.mu.Unlock()
	for _, check := range checks {
		if err := check(ctx); err != nil {
			return err
		}
	}
	r.mu.Lock()
	r.prepared = true
	r.mu.Unlock()
	return nil
}
func (r *Registry) Prepare(ctx context.Context) error {
	r.promoteMu.Lock()
	defer r.promoteMu.Unlock()
	return r.prepare(ctx)
}
func (r *Registry) Promote(ctx context.Context) error {
	r.promoteMu.Lock()
	defer r.promoteMu.Unlock()
	r.mu.Lock()
	if !r.passive {
		r.mu.Unlock()
		return nil
	}
	r.mu.Unlock()
	if err := r.prepare(ctx); err != nil {
		return err
	}
	if r.activate != nil {
		if err := r.activate(); err != nil {
			return err
		}
	}
	r.mu.Lock()
	jobs := r.jobs
	r.jobs = nil
	r.names = nil
	r.passive = false
	r.promoted = true
	r.mu.Unlock()
	for _, start := range jobs {
		start()
	}
	return nil
}

// Serve exposes no TCP endpoint. The parent directory and socket are owner-only.
func Serve(ctx context.Context) (func(), error) {
	path := os.Getenv("SUB2API_RELEASE_SOCKET")
	if path == "" {
		return func() {}, nil
	}
	if !filepath.IsAbs(path) {
		return nil, errors.New("release socket path must be absolute")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("release socket directory must be owner-only")
	}
	if previous, statErr := os.Lstat(path); statErr == nil {
		owner, ok := previous.Sys().(*syscall.Stat_t)
		if !ok || int(owner.Uid) != os.Geteuid() || previous.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("unsafe existing release socket")
		}
		if conn, err := net.DialTimeout("unix", path, time.Second); err == nil {
			conn.Close()
			return nil, errors.New("release socket already serving")
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, statErr
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		ln.Close()
		return nil, err
	}
	stop := func() { ln.Close(); os.Remove(path) }
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(2 * time.Minute))
				var request struct {
					Command string `json:"command"`
				}
				response := map[string]any{}
				if err := json.NewDecoder(conn).Decode(&request); err != nil {
					response["error"] = "invalid command"
				} else {
					switch request.Command {
					case "status":
						response = Default.Status()
					case "prepare":
						if err := Default.Prepare(ctx); err != nil {
							response["error"] = err.Error()
						} else {
							response = Default.Status()
						}
					case "promote":
						if err := Default.Promote(ctx); err != nil {
							response["error"] = err.Error()
						} else {
							response = Default.Status()
						}
					default:
						response["error"] = "unknown command"
					}
				}
				json.NewEncoder(conn).Encode(response)
			}()
		}
	}()
	return stop, nil
}
func Command(command string) error {
	if command != "status" && command != "prepare" && command != "promote" {
		return errors.New("release command must be status, prepare or promote")
	}
	path := os.Getenv("SUB2API_RELEASE_SOCKET")
	if strings.TrimSpace(path) == "" {
		return errors.New("SUB2API_RELEASE_SOCKET is required")
	}
	conn, err := net.DialTimeout("unix", path, 5*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(2 * time.Minute))
	if err := json.NewEncoder(conn).Encode(map[string]string{"command": command}); err != nil {
		return err
	}
	var response map[string]any
	if err := json.NewDecoder(conn).Decode(&response); err != nil {
		return err
	}
	json.NewEncoder(os.Stdout).Encode(response)
	if reason, ok := response["error"].(string); ok {
		return fmt.Errorf("release command failed: %s", reason)
	}
	return nil
}

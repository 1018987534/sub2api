// Run on the release host: isolated nginx, fixture servers, no production routes.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/coder/websocket"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}
func require(v bool, msg string) {
	if !v {
		panic(msg)
	}
}
func fixture(name string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Fixture-Instance", name)
		switch r.URL.Path {
		case "/sse":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			for i := 0; i < 64; i++ {
				fmt.Fprintf(w, "data: %s:%d\n\n", name, i)
				w.(http.Flusher).Flush()
				time.Sleep(80 * time.Millisecond)
			}
			fmt.Fprintf(w, "event: completed\ndata: %s\n\n", name)
			w.(http.Flusher).Flush()
		case "/ws":
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				kind, b, err := c.Read(r.Context())
				if err != nil {
					return
				}
				if err = c.Write(r.Context(), kind, append([]byte(name+":"), b...)); err != nil {
					return
				}
			}
		default:
			fmt.Fprint(w, name)
		}
	}))
}
func main() {
	root, err := os.MkdirTemp("", "sub2api-smooth-transport.")
	must(err)
	defer os.RemoveAll(root)
	old := fixture("old")
	defer old.Close()
	candidate := fixture("candidate")
	defer candidate.Close()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	cfg := filepath.Join(root, "nginx.conf")
	pid := filepath.Join(root, "nginx.pid")
	format := func(upstream string) string {
		return fmt.Sprintf("pid %s;\nerror_log %s/error.log info;\nworker_processes 1;\nevents {worker_connections 256;}\nhttp {access_log off;server {listen 127.0.0.1:%d; location / {proxy_pass %s;proxy_http_version 1.1;proxy_buffering off;proxy_read_timeout 30s;proxy_set_header Upgrade $http_upgrade;proxy_set_header Connection upgrade;}}}\n", pid, root, port, upstream)
	}
	must(os.WriteFile(cfg, []byte(format(old.URL)), 0600))
	nginx := exec.Command("nginx", "-p", root+"/", "-c", cfg, "-g", "daemon off;")
	nginx.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	nginx.Stdout = io.Discard
	nginx.Stderr = io.Discard
	must(nginx.Start())
	defer func() {
		exec.Command("nginx", "-p", root+"/", "-c", cfg, "-s", "quit").Run()
		done := make(chan struct{})
		go func() { nginx.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			syscall.Kill(-nginx.Process.Pid, syscall.SIGTERM)
			<-done
		}
	}()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	read := func() (string, error) {
		r, e := client.Get(base + "/who")
		if e != nil {
			return "", e
		}
		defer r.Body.Close()
		b, e := io.ReadAll(r.Body)
		if r.StatusCode != 200 {
			return "", fmt.Errorf("http=%d", r.StatusCode)
		}
		return string(b), e
	}
	for i := 0; i < 100; i++ {
		if value, e := read(); e == nil && value == "old" {
			break
		}
		time.Sleep(20 * time.Millisecond)
		if i == 99 {
			panic("nginx not ready")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, strings.Replace(base, "http:", "ws:", 1)+"/ws", nil)
	must(err)
	defer ws.CloseNow()
	turn := func(c *websocket.Conn, text string, want string) {
		must(c.Write(ctx, websocket.MessageText, []byte(text)))
		_, b, e := c.Read(ctx)
		must(e)
		require(string(b) == want+":"+text, "WS context changed or replayed")
	}
	turn(ws, "before", "old")
	sse, err := http.Get(base + "/sse")
	must(err)
	defer sse.Body.Close()
	scan := bufio.NewScanner(sse.Body)
	require(scan.Scan() && scan.Text() == "data: old:0", "SSE wrong initial instance")
	var requests, failures atomic.Int64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			_, e := read()
			requests.Add(1)
			if e != nil {
				failures.Add(1)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	reload := func(url string) {
		must(os.WriteFile(cfg, []byte(format(url)), 0600))
		b, e := exec.Command("nginx", "-p", root+"/", "-c", cfg, "-s", "reload").CombinedOutput()
		if e != nil {
			panic(string(b))
		}
	}
	// During a graceful reload both generations can accept a new connection
	// briefly. Check consecutive fresh connections before opening the next WS.
	waitForOrigin := func(want string) {
		stable := 0
		for i := 0; i < 100; i++ {
			value, err := read()
			must(err)
			require(value == "old" || value == "candidate", "unexpected origin during reload")
			if value == want {
				stable++
				if stable == 12 {
					return
				}
			} else {
				stable = 0
			}
			time.Sleep(20 * time.Millisecond)
		}
		panic("new connections did not settle on " + want)
	}
	// A rejected candidate does not change the currently serving config.
	before, err := os.ReadFile(cfg)
	must(err)
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer bad.Close()
	badResponse, err := client.Get(bad.URL)
	must(err)
	badResponse.Body.Close()
	require(badResponse.StatusCode == 503, "fixture candidate unexpectedly healthy")
	after, err := os.ReadFile(cfg)
	must(err)
	require(string(before) == string(after), "failed preflight changed origin")
	switchAt := time.Now()
	reload(candidate.URL)
	waitForOrigin("candidate")
	turn(ws, "after-switch", "old")
	newWS, _, err := websocket.Dial(ctx, strings.Replace(base, "http:", "ws:", 1)+"/ws", nil)
	must(err)
	defer newWS.CloseNow()
	turn(newWS, "new", "candidate")
	// Roll back new connections without killing either in-flight WS.
	reload(old.URL)
	waitForOrigin("old")
	turn(ws, "after-rollback", "old")
	turn(newWS, "after-rollback", "candidate")
	events := 1
	completed := false
	for scan.Scan() {
		line := scan.Text()
		if strings.HasPrefix(line, "data: old:") {
			events++
		}
		if line == "event: completed" {
			completed = true
		}
	}
	must(scan.Err())
	close(stop)
	<-done
	require(events == 64 && completed, "SSE lost events or terminal frame")
	require(failures.Load() == 0, "new connection failed during reload")
	require(time.Since(switchAt) > 4*time.Second, "SSE did not span cutover")
	json.NewEncoder(os.Stdout).Encode(map[string]any{"http_requests": requests.Load(), "http_failures": failures.Load(), "sse_events": events, "sse_completed": completed, "ws_old_turns": 3, "ws_new_turns": 2, "hot_rollback": true, "failed_preflight_kept_old": true, "fixture_only": true})
}

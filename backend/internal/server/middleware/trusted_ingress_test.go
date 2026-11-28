package middleware

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestTrustedIngressChecksRawPeerAndSecretBeforeHandling(t *testing.T) {
	secret := strings.Repeat("x", 43)
	path := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(path, []byte(secret+"\n"), 0o600))
	for _, tc := range []struct {
		name, peer, node, token string
		duplicate, legacy       bool
		code                    int
	}{
		{"valid relay", "172.30.0.1:2345", "vmiss-us-02", secret, false, false, 200},
		{"not my proxy", "198.51.100.5:2345", "vmiss-us-02", secret, false, false, 403},
		{"no secret", "172.30.0.1:2345", "vmiss-us-02", "", false, false, 403},
		{"unknown relay", "172.30.0.1:2345", "fake", secret, false, false, 403},
		{"duplicate node", "172.30.0.1:2345", "vmiss-us-02", secret, true, false, 403},
		{"direct app", "127.0.0.1:4444", "", "", false, false, 403},
		{"legacy", "198.51.100.5:2345", "vmiss-us-02", secret, false, true, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.ServerConfig{TrustedIngressPeer: "172.30.0.1", TrustedIngressTokenFile: path}
			if tc.legacy {
				cfg = config.ServerConfig{}
			}
			r := gin.New()
			r.Use(TrustedIngress(cfg))
			r.GET("/admin/settings", func(c *gin.Context) {
				require.Empty(t, c.Request.Header.Values(ingressNodeHeader))
				require.Empty(t, c.Request.Header.Values(ingressTokenHeader))
				node, _ := c.Request.Context().Value(ctxkey.IngressNodeID).(string)
				c.String(http.StatusOK, "%s", node)
			})
			req := httptest.NewRequest(http.MethodGet, "/admin/settings", nil)
			req.RemoteAddr = tc.peer
			req.Header.Set("X-Forwarded-For", "172.30.0.1")
			if tc.node != "" {
				req.Header.Set(ingressNodeHeader, tc.node)
			}
			if tc.token != "" {
				req.Header.Set(ingressTokenHeader, tc.token)
			}
			if tc.duplicate {
				req.Header.Add(ingressNodeHeader, "dmit-us-01")
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, tc.code, w.Code)
			if tc.code == 200 && !tc.legacy {
				require.Equal(t, tc.node, w.Body.String())
			} else {
				require.Empty(t, w.Body.String())
			}
		})
	}
}

func TestTrustedIngressKeepsLocalReadinessAvailable(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte(strings.Repeat("x", 43)), 0o600))
	r := gin.New()
	r.Use(TrustedIngress(config.ServerConfig{TrustedIngressPeer: "172.30.0.1", TrustedIngressTokenFile: file}))
	r.GET("/health/ready", func(c *gin.Context) { c.Status(http.StatusOK) })
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
	require.Equal(t, http.StatusOK, w.Code)
}

func TestTrustedIngressTokenRequiresPrivatePermissions(t *testing.T) {
	for _, tc := range []struct {
		mode os.FileMode
		ok   bool
	}{{0o600, true}, {0o640, true}, {0o660, false}, {0o644, false}} {
		mode := tc.mode
		t.Run(mode.String(), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "token")
			require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("x", 43)), mode))
			require.NoError(t, os.Chmod(path, mode))
			_, _, err := (config.ServerConfig{TrustedIngressPeer: "172.30.0.1", TrustedIngressTokenFile: path}).LoadTrustedIngress()
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "private")
			}
		})
	}
}

package handler

import (
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestWelfareSecureCookieIsNotSentOnHTTP(t *testing.T) {
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	https, err := url.Parse("https://example.test/redeem")
	require.NoError(t, err)
	httpURL, err := url.Parse("http://example.test/redeem")
	require.NoError(t, err)
	jar.SetCookies(https, []*http.Cookie{{Name: welfareDeviceCookie, Value: "signed-session-fixture", Path: "/", Secure: true, HttpOnly: true}})
	require.Len(t, jar.Cookies(https), 1)
	require.Empty(t, jar.Cookies(httpURL), "an HTTP page cannot retain the HTTPS-only redemption session")
}

func TestWelfareClientIPIgnoresSpoofedUntrustedForwarding(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	require.NoError(t, r.SetTrustedProxies([]string{"10.0.0.0/8"}))
	h := NewWelfareHandler(nil, nil, &config.Config{Server: config.ServerConfig{Mode: "release"}})
	r.GET("/", func(c *gin.Context) {
		ip.SetForwardedIPSettings(c, true, []string{"X-Fake-IP"})
		value, err := h.clientIP(c)
		if err != nil {
			c.Status(400)
			return
		}
		c.String(200, value)
	})
	for _, tt := range []struct {
		remote, xff, want string
		status            int
	}{
		{"203.0.113.1:8080", "198.51.100.2", "203.0.113.1", 200},
		{"10.0.0.1:8080", "198.51.100.2", "198.51.100.2", 200},
		{"10.0.0.1:8080", "198.51.100.2, 203.0.113.9", "203.0.113.9", 200},
		{"127.0.0.1:8080", "198.51.100.2", "", 400},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = tt.remote
		req.Header.Set("X-Forwarded-For", tt.xff)
		req.Header.Set("CF-Connecting-IP", "192.0.2.2")
		req.Header.Set("X-Fake-IP", "192.0.2.3")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		require.Equal(t, tt.status, rec.Code)
		require.Equal(t, tt.want, rec.Body.String())
	}
}
func TestWelfarePreparationRequiresAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	h := NewWelfareHandler(nil, nil, nil)
	h.Prepare(c)
	require.Equal(t, http.StatusUnauthorized, c.Writer.Status())
}
func TestWelfareErrorsDoNotExposeDatabaseDetails(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	welfareError(c, service.ErrWelfareClaimed)
	require.Equal(t, http.StatusConflict, c.Writer.Status())
}

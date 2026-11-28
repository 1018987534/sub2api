package middleware

import (
	"context"
	"crypto/subtle"
	"net/http"
	"net/netip"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
)

const (
	ingressNodeHeader  = "X-Sub2API-Ingress-Node-ID"
	ingressTokenHeader = "X-Sub2API-Ingress-Proxy-Token"
)

// TrustedIngress runs before any request logger, session binding or route handler.
// In single-control mode, a direct application request cannot bypass relay limits.
func TrustedIngress(cfg config.ServerConfig) gin.HandlerFunc {
	var peer netip.Addr
	var secret string
	if cfg.SingleControlIngress() {
		var err error
		peer, secret, err = cfg.LoadTrustedIngress()
		if err != nil {
			panic(err)
		}
	}
	return func(c *gin.Context) {
		request := c.Request
		nodes, tokens := request.Header.Values(ingressNodeHeader), request.Header.Values(ingressTokenHeader)
		request.Header.Del(ingressNodeHeader)
		request.Header.Del(ingressTokenHeader)
		if !peer.IsValid() {
			c.Next()
			return
		}
		// Docker and operator readiness probes don't traverse the proxy. They
		// never carry an ingress identity or reach application handlers.
		if len(nodes) == 0 && len(tokens) == 0 && request.Method == http.MethodGet {
			switch request.URL.Path {
			case "/health", "/health/live", "/health/ready":
				c.Next()
				return
			}
		}
		source, err := netip.ParseAddrPort(request.RemoteAddr)
		if err != nil || source.Addr().Unmap() != peer || len(nodes) != 1 || len(tokens) != 1 ||
			!validIngressNode(nodes[0]) || subtle.ConstantTimeCompare([]byte(tokens[0]), []byte(secret)) != 1 {
			c.Header("Cache-Control", "no-store")
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		c.Request = request.WithContext(context.WithValue(request.Context(), ctxkey.IngressNodeID, nodes[0]))
		c.Next()
	}
}

func validIngressNode(id string) bool {
	switch id {
	case "vmiss-us-01", "vmiss-us-02", "dmit-us-01", "ovh-us-01":
		return true
	}
	return false
}

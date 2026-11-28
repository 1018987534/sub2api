package config

import (
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

var trustedIngressTokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{32,128}$`)

func (c ServerConfig) SingleControlIngress() bool {
	return c.TrustedIngressPeer != ""
}

// LoadTrustedIngress accepts one private TCP peer, not a proxy CIDR or a forwarded address.
func (c ServerConfig) LoadTrustedIngress() (netip.Addr, string, error) {
	peer, err := netip.ParseAddr(c.TrustedIngressPeer)
	if err != nil || peer.Zone() != "" || !(peer.IsPrivate() || peer.IsLoopback()) {
		return netip.Addr{}, "", errors.New("server.trusted_ingress_peer must be a private or loopback IP")
	}
	if !filepath.IsAbs(c.TrustedIngressTokenFile) {
		return netip.Addr{}, "", errors.New("server.trusted_ingress_token_file must be an absolute path")
	}
	secret, err := os.Open(c.TrustedIngressTokenFile)
	if err != nil {
		return netip.Addr{}, "", errors.New("trusted ingress token file is not readable")
	}
	defer secret.Close()
	stat, err := secret.Stat()
	if err != nil || !stat.Mode().IsRegular() || stat.Mode().Perm()&0o027 != 0 || stat.Size() > 130 {
		return netip.Addr{}, "", errors.New("trusted ingress token file must be private and regular")
	}
	if stat.Mode().Perm()&0o040 != 0 {
		owner, ok := stat.Sys().(*syscall.Stat_t)
		if !ok || owner.Gid != uint32(os.Getgid()) {
			return netip.Addr{}, "", errors.New("trusted ingress token group-readable file must match the application group")
		}
	}
	data, err := io.ReadAll(io.LimitReader(secret, 131))
	token := strings.TrimSpace(string(data))
	if err != nil || len(data) > 130 || !trustedIngressTokenPattern.MatchString(token) {
		return netip.Addr{}, "", errors.New("trusted ingress token file has an invalid token")
	}
	return peer.Unmap(), token, nil
}

package ratelimit

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// TrustedProxies is the set of direct peers whose X-Forwarded-For / X-Real-IP headers are
// believed. Empty means the socket address is always the client.
type TrustedProxies []netip.Prefix

// ParseTrustedProxies reads a list of CIDRs or plain addresses ("10.0.0.0/8", "127.0.0.1").
func ParseTrustedProxies(items []string) (TrustedProxies, error) {
	var out TrustedProxies
	for _, s := range items {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("%q is neither an IP address nor a CIDR", s)
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

func (t TrustedProxies) contains(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range t {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// ClientAddr returns the address of the client that sent r. It is the socket peer unless the
// peer is a trusted proxy; then X-Forwarded-For is read from the right, skipping trusted
// proxies, and the first other address wins (entries further left were written by the client
// and could be forged). X-Real-IP is the fallback when X-Forwarded-For is absent.
//
// forwardedIgnored is true when an untrusted peer sent a forwarding header, which usually means
// TRUSTED_PROXIES is not set for a reverse proxy in front of the server.
func (t TrustedProxies) ClientAddr(r *http.Request) (addr netip.Addr, forwardedIgnored bool) {
	peer := remoteAddr(r.RemoteAddr)
	hasForwarded := r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Real-IP") != ""
	if !peer.IsValid() || !t.contains(peer) {
		return peer, hasForwarded && peer.IsValid()
	}
	if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
		hops := strings.Split(strings.Join(xff, ","), ",")
		for i := len(hops) - 1; i >= 0; i-- {
			a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
			if err != nil {
				return peer, false // garbage in the chain: do not guess past it
			}
			if !t.contains(a) {
				return a.Unmap(), false
			}
		}
		return peer, false // every hop is a trusted proxy
	}
	if a, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("X-Real-IP"))); err == nil {
		return a.Unmap(), false
	}
	return peer, false
}

func remoteAddr(s string) netip.Addr {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap()
	}
	host, _, err := net.SplitHostPort(s)
	if err != nil {
		host = s
	}
	a, _ := netip.ParseAddr(host)
	return a.Unmap()
}

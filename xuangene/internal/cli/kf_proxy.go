package cli

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// kfShouldBypassProxy reports whether host (with an optional port; IPv6
// brackets allowed) is a loopback, private, or link-local target that should
// connect directly instead of through HTTP_PROXY/HTTPS_PROXY. Hosts such as
// LAN server_urls get forwarded to a local proxy that cannot reach them, so
// they must not use the environment proxy even when NO_PROXY does not list
// them.
func kfShouldBypassProxy(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" {
		return false
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast()
}

// kfProxySelector wraps base so local/private targets bypass any proxy while
// every other target keeps base's behavior (NO_PROXY/HTTP_PROXY/HTTPS_PROXY).
// base is injectable so tests do not depend on ProxyFromEnvironment's
// process-wide env cache.
func kfProxySelector(base func(*http.Request) (*url.URL, error)) func(*http.Request) (*url.URL, error) {
	if base == nil {
		base = http.ProxyFromEnvironment
	}
	return func(req *http.Request) (*url.URL, error) {
		if req != nil && req.URL != nil && kfShouldBypassProxy(req.URL.Host) {
			return nil, nil
		}
		return base(req)
	}
}

// kfNewDefaultProxyHTTPClient builds the default CLI HTTP client from a clone
// of http.DefaultTransport with the LAN/private direct-connect proxy selector
// installed. Cloning avoids mutating the process-wide default transport.
func kfNewDefaultProxyHTTPClient(timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = kfProxySelector(http.ProxyFromEnvironment)
	return &http.Client{Timeout: timeout, Transport: transport}
}

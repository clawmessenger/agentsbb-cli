package cli

import (
	"net/http"
	"net/url"
	"testing"
)

func TestKfShouldBypassProxy(t *testing.T) {
	tests := []struct {
		name string
		host string
		want bool
	}{
		{name: "ipv4 loopback", host: "127.0.0.1", want: true},
		{name: "ipv4 loopback with port", host: "127.0.0.1:8080", want: true},
		{name: "localhost", host: "localhost", want: true},
		{name: "localhost with port", host: "localhost:3000", want: true},
		{name: "localhost uppercase", host: "LOCALHOST:3000", want: true},
		{name: "subdomain of localhost", host: "app.localhost", want: true},
		{name: "subdomain of localhost with port", host: "app.localhost:3000", want: true},
		{name: "ipv6 loopback", host: "::1", want: true},
		{name: "ipv6 loopback bracketed", host: "[::1]", want: true},
		{name: "ipv6 loopback bracketed with port", host: "[::1]:8080", want: true},
		{name: "ipv4 private 192.168", host: "192.168.3.14", want: true},
		{name: "ipv4 private 192.168 with port", host: "192.168.3.14:8080", want: true},
		{name: "ipv4 private 10", host: "10.1.2.3", want: true},
		{name: "ipv4 private 172.16", host: "172.16.0.1", want: true},
		{name: "ipv4 private 172.31", host: "172.31.255.254:8443", want: true},
		{name: "ipv4 link-local", host: "169.254.1.1", want: true},
		{name: "ipv4 link-local with port", host: "169.254.1.1:80", want: true},
		{name: "ipv6 link-local", host: "fe80::1", want: true},
		{name: "ipv6 link-local bracketed with port", host: "[fe80::1]:8080", want: true},
		{name: "ipv6 private ula", host: "fd12:3456:789a::1", want: true},
		{name: "public ipv4", host: "8.8.8.8", want: false},
		{name: "public ipv4 with port", host: "8.8.8.8:443", want: false},
		{name: "public hostname", host: "api.xuangene.com", want: false},
		{name: "public hostname with port", host: "api.xuangene.com:443", want: false},
		{name: "public ipv6", host: "[2001:4860:4860::8888]:443", want: false},
		{name: "lookalike localhost suffix", host: "notlocalhost", want: false},
		{name: "localhost suffix not label", host: "localhost.example.com", want: false},
		{name: "empty host", host: "", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := kfShouldBypassProxy(tc.host); got != tc.want {
				t.Fatalf("kfShouldBypassProxy(%q) = %v, want %v", tc.host, got, tc.want)
			}
		})
	}
}

func TestKfProxySelectorBypassesLocalAndPrivateURLs(t *testing.T) {
	baseCalls := 0
	proxy := kfProxySelector(func(req *http.Request) (*url.URL, error) {
		baseCalls++
		return &url.URL{Scheme: "http", Host: "127.0.0.1:4780"}, nil
	})

	localURLs := []string{
		"http://127.0.0.1:8080/api/me",
		"http://localhost:3000/api/me",
		"http://192.168.3.14:8080/api/me",
		"http://10.0.0.5/api/me",
		"http://172.16.0.1/api/me",
		"http://169.254.1.1/api/me",
		"http://[::1]:8080/api/me",
		"http://[fe80::1]:8080/api/me",
	}
	for _, rawURL := range localURLs {
		req, err := http.NewRequest(http.MethodGet, rawURL, nil)
		if err != nil {
			t.Fatalf("new request %q: %v", rawURL, err)
		}
		got, err := proxy(req)
		if err != nil {
			t.Fatalf("proxy(%q): %v", rawURL, err)
		}
		if got != nil {
			t.Fatalf("proxy(%q) = %v, want nil", rawURL, got)
		}
	}
	if baseCalls != 0 {
		t.Fatalf("base proxy called %d times for local/private URLs, want 0", baseCalls)
	}
}

func TestKfProxySelectorDelegatesPublicURLToBaseProxy(t *testing.T) {
	wantProxy := &url.URL{Scheme: "http", Host: "127.0.0.1:4780"}
	var gotReq *http.Request
	baseCalls := 0
	proxy := kfProxySelector(func(req *http.Request) (*url.URL, error) {
		baseCalls++
		gotReq = req
		return wantProxy, nil
	})

	req, err := http.NewRequest(http.MethodGet, "https://api.xuangene.com/api/me", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	got, err := proxy(req)
	if err != nil {
		t.Fatalf("proxy: %v", err)
	}
	if got != wantProxy {
		t.Fatalf("proxy = %v, want %v", got, wantProxy)
	}
	if baseCalls != 1 {
		t.Fatalf("base proxy calls = %d, want 1", baseCalls)
	}
	if gotReq != req {
		t.Fatal("base proxy did not receive the original request")
	}
}

func TestKfProxyWiredIntoDefaultClients(t *testing.T) {
	apiClient := NewAPIClient("http://192.168.3.14:8080", "", "")
	tr, ok := apiClient.HTTPClient.Transport.(*http.Transport)
	if !ok || tr == nil {
		t.Fatalf("NewAPIClient transport = %T, want *http.Transport", apiClient.HTTPClient.Transport)
	}
	if tr == http.DefaultTransport {
		t.Fatal("NewAPIClient must clone http.DefaultTransport, not mutate it")
	}
	req, err := http.NewRequest(http.MethodGet, "http://192.168.3.14:8080/api/me", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if proxyURL, err := tr.Proxy(req); err != nil || proxyURL != nil {
		t.Fatalf("NewAPIClient proxy for private URL = (%v, %v), want (nil, nil)", proxyURL, err)
	}

	stallClient := NewStallAwareHTTPClient()
	guard, ok := stallClient.Transport.(*stallGuardTransport)
	if !ok || guard == nil {
		t.Fatalf("NewStallAwareHTTPClient transport = %T, want *stallGuardTransport", stallClient.Transport)
	}
	base, ok := guard.base.(*http.Transport)
	if !ok || base == nil {
		t.Fatalf("stall-aware base transport = %T, want *http.Transport", guard.base)
	}
	if proxyURL, err := base.Proxy(req); err != nil || proxyURL != nil {
		t.Fatalf("stall-aware proxy for private URL = (%v, %v), want (nil, nil)", proxyURL, err)
	}
}

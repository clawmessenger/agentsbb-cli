package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestKfFetchURLBytesRejectsOversizedResponse(t *testing.T) {
	orig := kfFetchURLMaxBytes
	kfFetchURLMaxBytes = 16
	t.Cleanup(func() { kfFetchURLMaxBytes = orig })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 32)))
		if f, ok := w.(http.Flusher); ok {
			f.Flush() // force a streaming body without Content-Length
		}
	}))
	t.Cleanup(srv.Close)

	if _, err := fetchURLBytes(srv.URL, time.Second); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("oversized download error = %v, want size limit error", err)
	}

	small := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(small.Close)
	data, err := fetchURLBytes(small.URL, time.Second)
	if err != nil || string(data) != "ok" {
		t.Fatalf("small download = %q (%v), want ok", data, err)
	}
}

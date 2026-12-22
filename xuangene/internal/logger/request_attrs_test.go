package logger

import (
	"context"
	"net/http"
	"testing"

	chimw "github.com/go-chi/chi/v5/middleware"
)

func TestRequestAttrsIncludesRequestAndUserIDsOnly(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req = req.WithContext(context.WithValue(req.Context(), chimw.RequestIDKey, "req-1"))
	req.Header.Set("X-User-ID", "user-1")

	attrs := RequestAttrs(req)
	got := map[string]any{}
	for i := 0; i+1 < len(attrs); i += 2 {
		key, _ := attrs[i].(string)
		got[key] = attrs[i+1]
	}
	if got["request_id"] != "req-1" {
		t.Fatalf("request_id = %v, want req-1", got["request_id"])
	}
	if got["user_id"] != "user-1" {
		t.Fatalf("user_id = %v, want user-1", got["user_id"])
	}
	if _, ok := got["client_platform"]; ok {
		t.Fatalf("unexpected client_platform attr: %v", attrs)
	}
}

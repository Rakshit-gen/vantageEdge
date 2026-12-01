package router

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRetryRequiresBodylessGetOrHead(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		if !canRetryOrigin(httptest.NewRequest(method, "/", nil)) {
			t.Fatalf("bodyless %s failed retry check", method)
		}
		if canRetryOrigin(httptest.NewRequest(method, "/", strings.NewReader("body"))) {
			t.Fatalf("%s with a consumed body can be retried", method)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.Header.Set("Idempotency-Key", "client-key")
	if canRetryOrigin(req) {
		t.Fatal("POST with client-supplied key can be retried by the gateway router")
	}
}

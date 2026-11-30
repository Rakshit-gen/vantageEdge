package router

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCacheableResponse(t *testing.T) {
	tests := []struct {
		name   string
		header http.Header
		want   bool
	}{
		{"plain 200", http.Header{}, true},
		{"public cache-control", http.Header{"Cache-Control": {"public, max-age=60"}}, true},
		{"no-store", http.Header{"Cache-Control": {"no-store"}}, false},
		{"no-cache", http.Header{"Cache-Control": {"no-cache"}}, false},
		{"private", http.Header{"Cache-Control": {"private, max-age=60"}}, false},
		{"set-cookie", http.Header{"Set-Cookie": {"session=abc"}}, false},
		{"event stream", http.Header{"Content-Type": {"text/event-stream"}}, false},
		{"vary", http.Header{"Vary": {"Accept-Language"}}, false},
		{"gzip", http.Header{"Content-Encoding": {"gzip"}}, false},
		{"multiple cache-control fields", http.Header{"Cache-Control": {"max-age=60", "no-store"}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := cacheableResponse(&http.Response{Header: tt.header}); got != tt.want {
				t.Errorf("cacheableResponse(%v) = %v, want %v", tt.header, got, tt.want)
			}
		})
	}
}

func TestCacheBypassesCredentialsAndConditions(t *testing.T) {
	for _, name := range []string{"Authorization", "X-API-Key", "Cookie", "If-None-Match", "Range", "Cache-Control"} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			if !cacheableRequest(r, "public") {
				t.Fatal("plain public request should be eligible")
			}
			if cacheableRequest(r, "jwt") {
				t.Fatal("authenticated request should bypass")
			}
			r.Header.Set(name, "value")
			if cacheableRequest(r, "public") {
				t.Fatal("request header should bypass")
			}
		})
	}
}

func TestResolveSubdomain(t *testing.T) {
	tests := []struct {
		name    string
		host    string
		header  string
		want    string
		wantErr bool
	}{
		{name: "from host", host: "acme.vantageedge.dev", want: "acme"},
		{name: "from host with port", host: "acme.localhost:8000", want: "acme"},
		{name: "header overrides host", host: "vantageedge-gateway.onrender.com", header: "acme", want: "acme"},
		{name: "header used when host has no subdomain", host: "localhost:8000", header: "acme", want: "acme"},
		{name: "no header and unusable host", host: "localhost", wantErr: true},
		{name: "mixed-case host", host: "Acme.VantageEdge.dev", want: "acme"},
		{name: "mixed-case header", host: "localhost:8000", header: " ACME ", want: "acme"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &http.Request{Host: tt.host, Header: http.Header{}}
			if tt.header != "" {
				r.Header.Set("X-Tenant-Subdomain", tt.header)
			}
			got, err := resolveSubdomain(r)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestShouldStore(t *testing.T) {
	ok := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}}
	if !shouldStore(http.MethodGet, ok) {
		t.Error("a plain 200 GET should be stored")
	}
	if shouldStore(http.MethodHead, ok) {
		t.Error("a HEAD response must not be stored: its empty body would be replayed to GET")
	}
	if shouldStore(http.MethodGet, &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}}) {
		t.Error("a 404 should not be stored")
	}
}

func TestMatchErrorStatus(t *testing.T) {
	for err, want := range map[error]int{
		ErrTenantNotFound:                http.StatusNotFound,
		ErrTenantSuspended:               http.StatusForbidden,
		ErrNoMatchingRoute:               http.StatusNotFound,
		errors.New("control plane down"): http.StatusServiceUnavailable,
	} {
		if got, _ := matchErrorStatus(err); got != want {
			t.Errorf("matchErrorStatus(%v) = %d, want %d", err, got, want)
		}
	}
}

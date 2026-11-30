package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vantageedge/backend/internal/models"
)

// A gateway forwards the origin's redirect to the caller; it must not
// follow Location itself.
func TestProxyRequest_DoesNotFollowRedirects(t *testing.T) {
	var originHits int
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originHits++
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusTeapot)
	}))
	defer origin.Close()

	req := httptest.NewRequest(http.MethodGet, "http://tenant.gateway.example/start", nil)
	rp := NewReverseProxy(5_000_000_000)
	resp, cancel, err := rp.ProxyRequest(context.Background(), req, &models.Origin{URL: origin.URL}, nil, 0)
	if err != nil {
		t.Fatalf("ProxyRequest: %v", err)
	}
	defer cancel()
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusFound {
		t.Errorf("status = %d, want 302 (redirect passed through, not followed)", resp.StatusCode)
	}
	if got := resp.Header.Get("Location"); got != "/elsewhere" {
		t.Errorf("Location = %q, want /elsewhere", got)
	}
	if originHits != 1 {
		t.Errorf("origin hit %d times, want 1 (redirect not chased)", originHits)
	}
}

// An event stream must be flushed to the client incrementally, and its
// bytes must arrive intact.
func TestWriteResponse_StreamsEventStream(t *testing.T) {
	body := "data: one\n\ndata: two\n\n"
	resp := &http.Response{
		StatusCode:    http.StatusOK,
		Header:        http.Header{"Content-Type": {"text/event-stream"}},
		Body:          io.NopCloser(newSlowReader(body)),
		ContentLength: -1,
	}

	rec := httptest.NewRecorder()
	if err := (&ReverseProxy{}).WriteResponse(rec, resp); err != nil {
		t.Fatalf("WriteResponse: %v", err)
	}
	if !rec.Flushed {
		t.Error("expected the event stream to be flushed to the client")
	}
	if rec.Body.String() != body {
		t.Errorf("body = %q, want %q", rec.Body.String(), body)
	}
}

// newSlowReader hands back one byte per Read so a non-flushing copy would
// visibly buffer.
func newSlowReader(s string) io.Reader { return &slowReader{data: []byte(s)} }

type slowReader struct {
	data []byte
	pos  int
}

func (r *slowReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	p[0] = r.data[r.pos]
	r.pos++
	return 1, nil
}

// The origin must see its own host in the Host header, not the gateway's
// inbound host — origins that virtual-host otherwise 404 or misroute.
func TestProxyRequest_RewritesHostToOrigin(t *testing.T) {
	var gotHost, gotFwdHost string
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		gotFwdHost = r.Header.Get("X-Forwarded-Host")
		w.WriteHeader(http.StatusOK)
	}))
	defer origin.Close()

	req := httptest.NewRequest(http.MethodGet, "http://tenant.gateway.example/get", nil)
	req.RemoteAddr = "203.0.113.5:44444"

	rp := NewReverseProxy(5_000_000_000)
	resp, cancel, err := rp.ProxyRequest(context.Background(), req, &models.Origin{URL: origin.URL}, nil, 0)
	if err != nil {
		t.Fatalf("ProxyRequest: %v", err)
	}
	defer cancel()
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	originHost := origin.Listener.Addr().String()
	if gotHost != originHost {
		t.Errorf("origin saw Host %q, want %q", gotHost, originHost)
	}
	if gotFwdHost != "tenant.gateway.example" {
		t.Errorf("X-Forwarded-Host = %q, want the caller's original host", gotFwdHost)
	}
}

func TestProxyRequest_OriginWithTrailingSlash(t *testing.T) {
	var gotPath string
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
	}))
	defer origin.Close()

	req := httptest.NewRequest(http.MethodGet, "http://tenant.gateway.example/users/1", nil)
	rp := NewReverseProxy(5_000_000_000)
	resp, cancel, err := rp.ProxyRequest(context.Background(), req, &models.Origin{URL: origin.URL + "/"}, nil, 0)
	if err != nil {
		t.Fatalf("ProxyRequest: %v", err)
	}
	defer cancel()
	resp.Body.Close()
	if gotPath != "/users/1" {
		t.Errorf("origin saw path %q, want /users/1", gotPath)
	}
}

func TestRemoveHopByHop(t *testing.T) {
	h := http.Header{
		"Connection":       {"keep-alive, X-Hop-Token"},
		"X-Hop-Token":      {"secret"},
		"Trailer":          {"X-Checksum"},
		"Proxy-Connection": {"keep-alive"},
		"X-Kept":           {"yes"},
	}
	removeHopByHop(h)
	for _, gone := range []string{"Connection", "X-Hop-Token", "Trailer", "Proxy-Connection"} {
		if h.Get(gone) != "" {
			t.Errorf("%s was forwarded", gone)
		}
	}
	if h.Get("X-Kept") != "yes" {
		t.Error("an end-to-end header was stripped")
	}
}

func TestProxyRequestPreservesRequestTarget(t *testing.T) {
	targets := []string{
		"/object/a%2Fb?x=a%2fb&x=two",
		"/object/%252f?",
		"/object/%E2%98%83/",
		"/object/a/../b",
		"/object/%3F%23",
	}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.RequestURI)
	}))
	defer origin.Close()
	proxy := NewReverseProxy(time.Second)
	for _, target := range targets {
		t.Run(target, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, target, nil)
			resp, cancel, err := proxy.ProxyRequest(request.Context(), request, &models.Origin{URL: origin.URL + "/base%2F/"}, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer cancel()
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if want := "/base%2F" + target; string(body) != want {
				t.Fatalf("got %q, want %q", body, want)
			}
		})
	}
}

func TestWriteResponseForwardsTrailers(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Trailer", "Grpc-Status")
		_, _ = io.WriteString(w, "body")
		w.Header().Set("Grpc-Status", "0")
	}))
	defer origin.Close()
	rp := NewReverseProxy(time.Second)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp, cancel, err := rp.ProxyRequest(r.Context(), r, &models.Origin{URL: origin.URL}, nil, 0)
		if err != nil {
			http.Error(w, "upstream unavailable", http.StatusBadGateway)
			return
		}
		defer cancel()
		if err := rp.WriteResponse(w, resp); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer gateway.Close()

	resp, err := gateway.Client().Get(gateway.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "body" || resp.Trailer.Get("Grpc-Status") != "0" {
		t.Fatalf("body = %q, trailer = %v, error = %v", body, resp.Trailer, err)
	}
}

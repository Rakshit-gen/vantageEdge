package ingress

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTenantRequiresUnambiguousHost(t *testing.T) {
	p, err := New("example.test", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		host    string
		headers []string
		want    string
	}{
		{"Acme.Example.Test.:8443", nil, "acme"},
		{"acme.example.test", []string{"ACME"}, "acme"},
		{"acme.example.test", []string{"beta"}, ""},
		{"acme.example.test", []string{"acme", "acme"}, ""},
		{"acme.example.test.evil.test", nil, ""},
		{"child.acme.example.test", nil, ""},
		{"acme.example.test:invalid", nil, ""},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Host = tc.host
		r.Header["X-Tenant-Subdomain"] = tc.headers
		got, err := p.Tenant(r)
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("host %q and headers %v: got %q, error %v", tc.host, tc.headers, got, err)
		}
	}
}

func TestProxyIdentityUsesFirstUntrustedHop(t *testing.T) {
	p, err := New("example.test", "10.0.0.0/24")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, peer, chain, ip, proto string
	}{
		{"direct", "192.0.2.5:80", "203.0.113.3", "192.0.2.5", "http"},
		{"trusted", "10.0.0.10:80", "203.0.113.3, 192.0.2.7, 10.0.0.8", "192.0.2.7", "https"},
		{"invalid", "10.0.0.10:80", "not-an-address", "10.0.0.10", "http"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "http://acme.example.test/", nil)
			r.RemoteAddr = tc.peer
			r.Header.Set("X-Forwarded-For", tc.chain)
			r.Header.Set("X-Forwarded-Proto", "https")
			r.Header.Set("Forwarded", "for=203.0.113.3")
			r.Header.Set("X-Real-IP", "203.0.113.3")
			r.Header.Set("X-Tenant-Subdomain", "acme")
			r = p.WithIdentity(r)
			id := FromRequest(r)
			headers := r.Header.Clone()
			SetForwarding(headers, r)
			if id.IP != tc.ip || id.Proto != tc.proto || headers.Get("X-Forwarded-For") != id.IP ||
				headers.Get("X-Forwarded-Proto") != id.Proto || headers.Get("Forwarded") != "" ||
				headers.Get("X-Real-IP") != "" || headers.Get("X-Tenant-Subdomain") != "" {
				t.Fatalf("identity %+v, forwarded headers %v", id, headers)
			}
		})
	}
}

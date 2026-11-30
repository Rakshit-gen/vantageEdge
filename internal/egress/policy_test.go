package egress

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestProductionAddressPolicy(t *testing.T) {
	policy, err := New("10.1.2.0/24 fd00:1234::/48 fd00:ec2::/48", "")
	if err != nil {
		t.Fatal(err)
	}
	for ip, want := range map[string]bool{
		"1.1.1.1": true, "2606:4700::1111": true, "10.1.2.3": true, "fd00:1234::1": true,
		"10.1.3.4": false, "127.0.0.1": false, "::ffff:127.0.0.1": false, "::1": false,
		"169.254.169.254": false, "100.100.100.200": false, "168.63.129.16": false,
		"fe80::1": false, "fd00:ec2::254": false, "64:ff9b::a9fe:a9fe": false,
	} {
		if got := policy.allows(netip.MustParseAddr(ip)); got != want {
			t.Errorf("allows(%q) = %v, want %v", ip, got, want)
		}
	}
	if _, err := New("0.0.0.0/0", ""); err == nil {
		t.Fatal("accepted an unrestricted private allowlist")
	}
}

func TestProductionTransportDoesNotReachLoopback(t *testing.T) {
	dst := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("forbidden fixture received an HTTP request")
		w.WriteHeader(http.StatusOK)
	}))
	dst.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			t.Error("forbidden fixture received a TCP connection")
		}
	}
	dst.Start()
	defer dst.Close()
	_, port, _ := net.SplitHostPort(dst.Listener.Addr().String())
	policy, err := New("", port)
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Transport: policy.Transport(&http.Transport{})}
	resp, err := c.Get(dst.URL)
	if err == nil {
		resp.Body.Close()
		t.Fatal("loopback request was admitted")
	}
}

func TestDialValidatesAllAnswersAndUsesNumericAddress(t *testing.T) {
	p, err := New("", "")
	if err != nil {
		t.Fatal(err)
	}
	public := netip.MustParseAddr("1.1.1.1")
	private := netip.MustParseAddr("10.0.0.10")
	dialErr := errors.New("test stops before opening a socket")
	for _, tc := range []struct {
		answers  []netip.Addr
		wantDial bool
	}{
		{[]netip.Addr{public, private}, false},
		{[]netip.Addr{public}, true},
		{[]netip.Addr{private}, false},
	} {
		lookups, calls := 0, 0
		_, err := p.dialResolved(context.Background(), "tcp", "fixture.example:443",
			func(_ context.Context, _, _ string) ([]netip.Addr, error) {
				lookups++
				return tc.answers, nil
			}, func(_ context.Context, _, address string) (net.Conn, error) {
				calls++
				if address != "1.1.1.1:443" {
					t.Errorf("dialed address %q", address)
				}
				return nil, dialErr
			})
		if lookups != 1 || (calls == 1) != tc.wantDial || err == nil {
			t.Fatalf("answers=%v lookups=%d dials=%d err=%v", tc.answers, lookups, calls, err)
		}
	}
}

func TestValidateOriginURL(t *testing.T) {
	for url, want := range map[string]bool{
		"https://example.test/v1": true, "http://[::1]:8080/base": true,
		"/relative": false, "ftp://example.test": false, "https://name@example.test": false,
		"https://example.test/#fragment": false, "https://example.test:": false,
		"https://example.test:65536": false,
	} {
		if err := ValidateOriginURL(url); (err == nil) != want {
			t.Errorf("%q: got %v, want valid=%v", url, err, want)
		}
	}
}

// Package egress applies the gateway's production upstream network policy.
package egress

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var privateRanges = prefixes("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7")

var specialRanges = prefixes(
	"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24",
	"192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24",
	"240.0.0.0/4", "168.63.129.16/32", "2001::/23", "2001:db8::/32", "2002::/16", "fd00:ec2::254/128",
)
var publicIPv6 = netip.MustParsePrefix("2000::/3")

func prefixes(values ...string) []netip.Prefix {
	result := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		result = append(result, netip.MustParsePrefix(value))
	}
	return result
}

func contains(ranges []netip.Prefix, addr netip.Addr) bool {
	for _, prefix := range ranges {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

type Policy struct {
	private []netip.Prefix
	ports   map[string]bool
}

func New(privateCIDRs, extraPorts string) (*Policy, error) {
	p := &Policy{ports: map[string]bool{"80": true, "443": true}}
	for _, value := range strings.Fields(privateCIDRs) {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, fmt.Errorf("invalid private upstream CIDR %q: %w", value, err)
		}
		valid := false
		for _, private := range privateRanges {
			if prefix.Bits() >= private.Bits() && private.Contains(prefix.Masked().Addr()) {
				valid = true
				break
			}
		}
		if !valid {
			return nil, fmt.Errorf("upstream CIDR %q must be within a private range", value)
		}
		p.private = append(p.private, prefix.Masked())
	}
	for _, value := range strings.Fields(extraPorts) {
		port, err := strconv.ParseUint(value, 10, 16)
		if err != nil || port == 0 || strconv.FormatUint(port, 10) != value {
			return nil, fmt.Errorf("invalid upstream port %q", value)
		}
		p.ports[value] = true
	}
	return p, nil
}

func (p *Policy) allows(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.Zone() != "" || contains(specialRanges, addr) {
		return false
	}
	if addr.IsPrivate() {
		return contains(p.private, addr)
	}
	return addr.Is4() || publicIPv6.Contains(addr)
}

// Transport applies the policy to every HTTP request and every new TCP dial.
// It replaces environment proxy settings so resolution and dialing occur in
// this process. TLS still verifies the origin name from the request URL.
func (p *Policy) Transport(base *http.Transport) http.RoundTripper {
	t := base.Clone()
	t.Proxy = nil
	t.DialContext = p.dial
	t.DialTLS = nil
	t.DialTLSContext = nil
	return guardedTransport{policy: p, transport: t}
}

type guardedTransport struct {
	policy    *Policy
	transport *http.Transport
}

var ErrInvalidOriginURL = errors.New("origin URL must be an absolute HTTP or HTTPS URL without user information or a fragment")

// ValidateOriginURL checks syntax without triggering DNS queries or outbound
// connections in the administrative request path.
func ValidateOriginURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || !validOriginURL(u) {
		return ErrInvalidOriginURL
	}
	return nil
}

func validOriginURL(u *url.URL) bool {
	if (u.Scheme != "http" && u.Scheme != "https") || u.User != nil ||
		u.Hostname() == "" || u.Opaque != "" || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		return err == nil && n > 0 && strconv.FormatUint(n, 10) == port
	}
	return true
}

func (g guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !validOriginURL(req.URL) {
		return nil, ErrInvalidOriginURL
	}
	if port := req.URL.Port(); port != "" && !g.policy.ports[port] {
		return nil, errors.New("upstream port rejected by egress policy")
	}
	return g.transport.RoundTrip(req)
}

func (p *Policy) dial(ctx context.Context, network, target string) (net.Conn, error) {
	dialer := net.Dialer{KeepAlive: 30 * time.Second}
	return p.dialResolved(ctx, network, target, net.DefaultResolver.LookupNetIP, dialer.DialContext)
}

func (p *Policy) dialResolved(ctx context.Context, network, target string,
	lookup func(context.Context, string, string) ([]netip.Addr, error),
	dial func(context.Context, string, string) (net.Conn, error),
) (net.Conn, error) {
	host, port, err := net.SplitHostPort(target)
	if err != nil || !p.ports[port] {
		return nil, errors.New("upstream dial address rejected by egress policy")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	addresses, err := lookup(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	// Reject mixed answers before opening any connection.
	for _, addr := range addresses {
		if !p.allows(addr) {
			return nil, errors.New("upstream address rejected by egress policy")
		}
	}
	var dialErr error = errors.New("upstream has no usable addresses")
	for _, addr := range addresses {
		conn, err := dial(ctx, network, net.JoinHostPort(addr.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
		dialErr = err
	}
	return nil, dialErr
}

// Package ingress resolves gateway requests at the ingress trust boundary.
package ingress

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
)

type Policy struct {
	domain  string
	trusted []netip.Prefix
}

func New(domain, proxies string) (*Policy, error) {
	domain, err := hostname(domain)
	if err != nil {
		return nil, fmt.Errorf("gateway domain: %w", err)
	}
	p := &Policy{domain: domain}
	for _, raw := range strings.Fields(proxies) {
		prefix, err := netip.ParsePrefix(raw)
		if err != nil || prefix.Bits() == 0 || prefix.Addr().Is4In6() {
			return nil, errors.New("invalid trusted proxy CIDR")
		}
		p.trusted = append(p.trusted, prefix.Masked())
	}
	return p, nil
}

func hostname(host string) (string, error) {
	if h, port, err := net.SplitHostPort(host); err == nil {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return "", errors.New("invalid HTTP host port")
		}
		host = h
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if len(host) > 253 {
		return "", errors.New("invalid HTTP hostname")
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", errors.New("invalid HTTP hostname")
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return "", errors.New("invalid HTTP hostname")
			}
		}
	}
	return host, nil
}

func (p *Policy) Tenant(r *http.Request) (string, error) {
	host, err := hostname(r.Host)
	if err != nil {
		return "", err
	}
	tenant, ok := strings.CutSuffix(host, "."+p.domain)
	if !ok || strings.Contains(tenant, ".") {
		return "", errors.New("host is outside the tenant namespace")
	}
	headers := r.Header.Values("X-Tenant-Subdomain")
	if len(headers) > 1 || (len(headers) == 1 && !strings.EqualFold(strings.TrimSpace(headers[0]), tenant)) {
		return "", errors.New("ambiguous tenant")
	}
	return tenant, nil
}

func (p *Policy) trusts(ip netip.Addr) bool {
	if p == nil {
		return false
	}
	for _, prefix := range p.trusted {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

type identityKey struct{}

type Identity struct {
	IP    string
	Proto string
}

func FromRequest(r *http.Request) Identity {
	if id, ok := r.Context().Value(identityKey{}).(Identity); ok {
		return id
	}
	return (*Policy)(nil).resolve(r)
}

func (p *Policy) WithIdentity(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), identityKey{}, p.resolve(r)))
}

func (p *Policy) resolve(r *http.Request) Identity {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, _ := netip.ParseAddr(host)
	ip = ip.Unmap()
	id := Identity{Proto: "http"}
	if r.TLS != nil {
		id.Proto = "https"
	}
	if !ip.IsValid() {
		return id
	}
	id.IP = ip.String()
	if !p.trusts(ip) {
		return id
	}
	// The final trusted proxy must append the peer it actually observed.
	// Traverse from the socket peer toward the first untrusted hop.
	values := r.Header.Values("X-Forwarded-For")
	for i := len(values) - 1; i >= 0 && p.trusts(ip); i-- {
		hops := strings.Split(values[i], ",")
		for j := len(hops) - 1; j >= 0 && p.trusts(ip); j-- {
			next, err := netip.ParseAddr(strings.TrimSpace(hops[j]))
			if err != nil || next.Zone() != "" {
				return id
			}
			ip = next.Unmap()
		}
	}
	if ip.IsValid() {
		id.IP = ip.String()
	}
	if values := r.Header.Values("X-Forwarded-Proto"); len(values) == 1 && (values[0] == "http" || values[0] == "https") {
		id.Proto = values[0]
	}
	return id
}

func SetForwarding(dst http.Header, r *http.Request) {
	for name := range dst {
		key := strings.ToLower(name)
		if key == "forwarded" || key == "x-real-ip" || key == "x-tenant-subdomain" ||
			strings.HasPrefix(key, "x-forwarded-") {
			delete(dst, name)
		}
	}
	id := FromRequest(r)
	if id.IP != "" {
		dst.Set("X-Forwarded-For", id.IP)
	}
	dst.Set("X-Forwarded-Proto", id.Proto)
	dst.Set("X-Forwarded-Host", r.Host)
}

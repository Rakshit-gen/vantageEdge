// Package configtls configures TLS for the gateway configuration channel.
package configtls

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"google.golang.org/grpc/credentials"
)

// Load returns transport credentials for the selected side. Leaf certificate
// and trust files are reloaded at each handshake. Changing the gateway URI
// allowlist or server DNS name requires a restart.
func Load(production, server bool) (credentials.TransportCredentials, error) {
	certFile := os.Getenv("CONFIG_RPC_CERT_FILE")
	keyFile := os.Getenv("CONFIG_RPC_KEY_FILE")
	caFile := os.Getenv("CONFIG_RPC_CA_FILE")
	if !production && certFile == "" && keyFile == "" && caFile == "" {
		return nil, nil
	}
	if certFile == "" || keyFile == "" || caFile == "" {
		return nil, errors.New("CONFIG_RPC_CERT_FILE, CONFIG_RPC_KEY_FILE and CONFIG_RPC_CA_FILE are required")
	}
	loadLeaf := func() (*tls.Certificate, error) {
		leaf, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			return nil, err
		}
		now := time.Now()
		if leaf.Leaf == nil || now.Before(leaf.Leaf.NotBefore) || !now.Before(leaf.Leaf.NotAfter) {
			return nil, errors.New("configuration RPC certificate is outside its validity period")
		}
		return &leaf, nil
	}
	if _, err := loadLeaf(); err != nil {
		return nil, fmt.Errorf("load configuration RPC leaf: %w", err)
	}
	loadRoots := func() (*x509.CertPool, error) {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("CONFIG_RPC_CA_FILE contains no CA certificates")
		}
		return pool, nil
	}
	if _, err := loadRoots(); err != nil {
		return nil, err
	}
	config := &tls.Config{MinVersion: tls.VersionTLS13}
	if server {
		identities := strings.Fields(os.Getenv("CONFIG_RPC_GATEWAY_IDENTITIES"))
		if len(identities) == 0 {
			return nil, errors.New("CONFIG_RPC_GATEWAY_IDENTITIES must list allowed gateway URI SANs")
		}
		config.ClientAuth = tls.RequireAndVerifyClientCert
		config.GetCertificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return loadLeaf() }
		config.VerifyConnection = func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return errors.New("gateway workload certificate is required")
			}
			for _, uri := range state.PeerCertificates[0].URIs {
				for _, identity := range identities {
					if uri.String() == identity {
						return nil
					}
				}
			}
			return errors.New("gateway workload identity is not authorized")
		}
	} else {
		config.ServerName = os.Getenv("CONFIG_RPC_SERVER_NAME")
		if config.ServerName == "" {
			return nil, errors.New("CONFIG_RPC_SERVER_NAME is required")
		}
		config.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return loadLeaf() }
	}
	return &rotatingCredentials{base: config, roots: loadRoots}, nil
}

type rotatingCredentials struct {
	base  *tls.Config
	roots func() (*x509.CertPool, error)
}

func (c *rotatingCredentials) Info() credentials.ProtocolInfo {
	return credentials.NewTLS(c.base).Info()
}

func (c *rotatingCredentials) Clone() credentials.TransportCredentials {
	return &rotatingCredentials{base: c.base.Clone(), roots: c.roots}
}

func (c *rotatingCredentials) OverrideServerName(name string) error {
	c.base.ServerName = name
	return nil
}

func (c *rotatingCredentials) ClientHandshake(ctx context.Context, authority string, raw net.Conn) (net.Conn, credentials.AuthInfo, error) {
	roots, err := c.roots()
	if err != nil {
		return nil, nil, err
	}
	config := c.base.Clone()
	config.RootCAs = roots
	return bindPeerExpiry(credentials.NewTLS(config).ClientHandshake(ctx, authority, raw))
}

func (c *rotatingCredentials) ServerHandshake(raw net.Conn) (net.Conn, credentials.AuthInfo, error) {
	roots, err := c.roots()
	if err != nil {
		return nil, nil, err
	}
	config := c.base.Clone()
	config.ClientCAs = roots
	return bindPeerExpiry(credentials.NewTLS(config).ServerHandshake(raw))
}

func bindPeerExpiry(conn net.Conn, auth credentials.AuthInfo, err error) (net.Conn, credentials.AuthInfo, error) {
	if err != nil {
		return conn, auth, err
	}
	tlsInfo, ok := auth.(credentials.TLSInfo)
	if !ok || len(tlsInfo.State.PeerCertificates) == 0 {
		_ = conn.Close()
		return nil, nil, errors.New("configuration RPC peer certificate is missing")
	}
	expires := tlsInfo.State.PeerCertificates[0].NotAfter
	for _, cert := range tlsInfo.State.PeerCertificates[1:] {
		if cert.NotAfter.Before(expires) {
			expires = cert.NotAfter
		}
	}
	timer := time.AfterFunc(time.Until(expires), func() { _ = conn.Close() })
	return &expiringConn{Conn: conn, timer: timer}, auth, nil
}

type expiringConn struct {
	net.Conn
	timer *time.Timer
}

func (c *expiringConn) Close() error {
	c.timer.Stop()
	return c.Conn.Close()
}

// Package configtls configures TLS for the gateway configuration channel.
package configtls

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"google.golang.org/grpc/credentials"
)

// Load returns transport credentials for the selected side. Leaf certificate
// files are reloaded at each handshake. Trust and identity changes require a
// process restart.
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
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("CONFIG_RPC_CA_FILE contains no CA certificates")
	}
	config := &tls.Config{MinVersion: tls.VersionTLS13}
	if server {
		identities := strings.Fields(os.Getenv("CONFIG_RPC_GATEWAY_IDENTITIES"))
		if len(identities) == 0 {
			return nil, errors.New("CONFIG_RPC_GATEWAY_IDENTITIES must list allowed gateway URI SANs")
		}
		config.ClientCAs = pool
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
		config.RootCAs = pool
		config.ServerName = os.Getenv("CONFIG_RPC_SERVER_NAME")
		if config.ServerName == "" {
			return nil, errors.New("CONFIG_RPC_SERVER_NAME is required")
		}
		config.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return loadLeaf() }
	}
	return credentials.NewTLS(config), nil
}

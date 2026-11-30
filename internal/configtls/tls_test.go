package configtls

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

func TestConfigRPCWorkloadIdentity(t *testing.T) {
	dir := t.TempDir()
	write := func(name, kind string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	now := time.Now()
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caPub, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, caPub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_RPC_CA_FILE", write("ca.pem", "CERTIFICATE", caDER))
	t.Setenv("CONFIG_RPC_GATEWAY_IDENTITIES", "spiffe://test/gateway")
	t.Setenv("CONFIG_RPC_SERVER_NAME", "config.test")

	leaf := func(name string, serial int64, usage x509.ExtKeyUsage, identity string) {
		t.Helper()
		pk, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		cert := &x509.Certificate{
			SerialNumber: big.NewInt(serial), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Minute),
			ExtKeyUsage: []x509.ExtKeyUsage{usage}, DNSNames: []string{"config.test"},
		}
		if identity != "" {
			uri, err := url.Parse(identity)
			if err != nil {
				t.Fatal(err)
			}
			cert.URIs = []*url.URL{uri}
		}
		der, err := x509.CreateCertificate(rand.Reader, cert, ca, pk, caKey)
		if err != nil {
			t.Fatal(err)
		}
		keyDER, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("CONFIG_RPC_CERT_FILE", write(name+".pem", "CERTIFICATE", der))
		t.Setenv("CONFIG_RPC_KEY_FILE", write(name+".key", "PRIVATE KEY", keyDER))
	}
	leaf("server", 2, x509.ExtKeyUsageServerAuth, "")
	serverCreds, err := Load(true, true)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(grpc.Creds(serverCreds))
	healthpb.RegisterHealthServer(server, health.NewServer())
	go server.Serve(listener)
	defer server.Stop()

	for _, tc := range []struct {
		name, identity string
		serial         int64
		allowed        bool
	}{
		{"authorized", "spiffe://test/gateway", 3, true},
		{"other workload", "spiffe://test/other", 4, false},
		{"plaintext", "", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			creds := insecure.NewCredentials()
			if tc.identity != "" {
				leaf(tc.name, tc.serial, x509.ExtKeyUsageClientAuth, tc.identity)
				var err error
				creds, err = Load(true, false)
				if err != nil {
					t.Fatal(err)
				}
			}
			conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(creds))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, err = healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
			if (err == nil) != tc.allowed {
				t.Fatalf("RPC error = %v, allowed = %v", err, tc.allowed)
			}
		})
	}
}

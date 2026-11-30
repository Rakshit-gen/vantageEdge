package configtls

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vantageedge/backend/api/proto/configpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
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
	caPath := write("ca.pem", "CERTIFICATE", caDER)
	t.Setenv("CONFIG_RPC_CA_FILE", caPath)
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
	configpb.RegisterConfigServiceServer(server, testConfigService{})
	go server.Serve(listener)
	defer server.Stop()

	var authorized credentials.TransportCredentials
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
			if tc.allowed {
				authorized = creds
			}
			conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(creds))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			api := configpb.NewConfigServiceClient(conn)
			cfg, err := api.GetTenantConfig(ctx, &configpb.GetTenantConfigRequest{Subdomain: "acme"})
			if (err == nil) != tc.allowed || (err == nil && cfg.Subdomain != "acme") {
				t.Fatalf("config = %v, err = %v, allowed = %v", cfg, err, tc.allowed)
			}
			watch, err := api.StreamConfigUpdates(ctx, &configpb.StreamConfigUpdatesRequest{})
			if err == nil {
				_, err = watch.Recv()
			}
			if (err == nil) != tc.allowed {
				t.Fatalf("stream error = %v, allowed = %v", err, tc.allowed)
			}
		})
	}
	otherPub, otherKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherDER, err := x509.CreateCertificate(rand.Reader, ca, ca, otherPub, otherKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		der   []byte
		allow bool
	}{
		{"removed-old-ca", otherDER, false},
		{"restored-old-ca", caDER, true},
	} {
		if err := os.Rename(write(tc.name+".pem", "CERTIFICATE", tc.der), caPath); err != nil {
			t.Fatal(err)
		}
		conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(authorized))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, err = configpb.NewConfigServiceClient(conn).GetTenantConfig(ctx, &configpb.GetTenantConfigRequest{})
		cancel()
		conn.Close()
		if (err == nil) != tc.allow {
			t.Fatalf("after trust update %q: got %v; allow=%v", tc.name, err, tc.allow)
		}
	}
}

type testConfigService struct {
	configpb.UnimplementedConfigServiceServer
}

func (testConfigService) GetTenantConfig(_ context.Context, req *configpb.GetTenantConfigRequest) (*configpb.TenantConfig, error) {
	return &configpb.TenantConfig{Subdomain: req.Subdomain}, nil
}

func (testConfigService) StreamConfigUpdates(_ *configpb.StreamConfigUpdatesRequest, stream configpb.ConfigService_StreamConfigUpdatesServer) error {
	return stream.Send(&configpb.ConfigUpdateEvent{TenantId: "test-tenant"})
}

func TestPeerExpiryClosesEstablishedConnection(t *testing.T) {
	left, right := net.Pipe()
	defer right.Close()
	auth := credentials.TLSInfo{State: tls.ConnectionState{PeerCertificates: []*x509.Certificate{{
		NotAfter: time.Now().Add(50 * time.Millisecond),
	}}}}
	connection, _, err := bindPeerExpiry(left, auth, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if err := right.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var buf [1]byte
	if _, err := right.Read(buf[:]); err != io.EOF {
		t.Fatalf("connection not closed at peer expiry: %v", err)
	}
}

package grpcbites_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/bitetest"
	"github.com/nevindra/bites/modules/grpcbites"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

// issue makes a certificate for cn signed by parent (self-signed when parent is nil).
func issue(t *testing.T, cn string, parent *tls.Certificate, ca bool) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: cn},
		DNSNames:     []string{cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
	}
	if ca {
		tmpl.IsCA, tmpl.BasicConstraintsValid = true, true
	}
	signer, signerKey := tmpl, any(key)
	if parent != nil {
		signer, signerKey = parent.Leaf, parent.PrivateKey
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signer, &key.PublicKey, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

func TestAPolicyReadsTheVerifiedClientCertificateOfAnMTLSCall(t *testing.T) {
	ca := issue(t, "test-ca", nil, true)
	pool := x509.NewCertPool()
	pool.AddCert(ca.Leaf)
	serverCert := issue(t, "localhost", &ca, false)
	clientCert := issue(t, "orders-svc", &ca, false)

	onlyOrders := bites.Allow(func(_ context.Context, r bites.Request) error {
		chains := r.VerifiedChains()
		if len(chains) == 0 {
			return bites.Unauthorized("a client certificate is required")
		}
		if cn := chains[0][0].Subject.CommonName; cn != "orders-svc" {
			return bites.Forbidden("%s may not call this", cn)
		}
		return nil
	})
	app := bites.New()
	lis := bufconn.Listen(1 << 20)
	srv := grpcbites.New(app, grpcbites.Options{Listener: lis, TLS: &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientCAs: pool, ClientAuth: tls.VerifyClientCertIfGiven}})
	srv.Require(onlyOrders).RegisterService(&echoDesc, &echo{})
	bitetest.New(t, app)

	dial := func(certs ...tls.Certificate) echoClient {
		creds := credentials.NewTLS(&tls.Config{RootCAs: pool, ServerName: "localhost", Certificates: certs})
		conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }), grpc.WithTransportCredentials(creds))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return echoClient{conn}
	}
	if got, err := dial(clientCert).Echo(context.Background(), "hi"); err != nil || got != "hi" {
		t.Fatalf("with the client certificate: %q, %v", got, err)
	}
	_, err := dial().Echo(context.Background(), "hi")
	if st := status.Convert(err); st.Code() != codes.Unauthenticated || st.Message() != "a client certificate is required" {
		t.Fatalf("without one: %v", err)
	}
	other := issue(t, "billing-svc", &ca, false)
	if _, err := dial(other).Echo(context.Background(), "hi"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("another service's certificate: %v", err)
	}
}

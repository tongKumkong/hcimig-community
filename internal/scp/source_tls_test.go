package scp

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"net"
	"testing"
	"time"
)

func makeCert(t *testing.T, cn string, parent *x509.Certificate, parentKey *ecdsa.PrivateKey, isCA bool) (*x509.Certificate, *ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: isCA, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		// like the real node certificate: names that are not the address dialled
		DNSNames: []string{"localhost", "node.cluster.example"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	if parent == nil {
		parent, parentKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return c, key, der
}

// The reader trusts a port whose certificate the cluster's authority signed,
// whatever its names, and no other; the authority is taken as SCP sends it
// (base64 of DER) and as PEM.
func TestClusterTLS(t *testing.T) {
	ca, caKey, caDER := makeCert(t, "cluster authority", nil, nil, true)
	_, _, node := makeCert(t, "node", ca, caKey, false)
	_, _, stranger := makeCert(t, "node", nil, nil, false)
	for name, text := range map[string]string{
		"base64 DER": base64.StdEncoding.EncodeToString(caDER),
		"PEM":        string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})),
	} {
		cfg, err := clusterTLS(text)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := cfg.VerifyPeerCertificate([][]byte{node}, nil); err != nil {
			t.Errorf("%s: the cluster's own node was refused: %v", name, err)
		}
		if err := cfg.VerifyPeerCertificate([][]byte{stranger}, nil); err == nil {
			t.Errorf("%s: a certificate from elsewhere was accepted", name)
		}
		if err := cfg.VerifyPeerCertificate(nil, nil); err == nil {
			t.Errorf("%s: no certificate was accepted", name)
		}
	}
	for _, bad := range []string{"", "not a certificate", base64.StdEncoding.EncodeToString([]byte("junk"))} {
		if _, err := clusterTLS(bad); err == nil {
			t.Errorf("authority %q was taken", bad)
		}
	}
}

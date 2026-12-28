package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

type testCert struct {
	der []byte
	key *ecdsa.PrivateKey
	crt *x509.Certificate
}

func (c testCert) fingerprint() string {
	sum := sha256.Sum256(c.der)
	return hex.EncodeToString(sum[:])
}

func newTestCert(t *testing.T, name string, ca *testCert, notAfter time.Time) testCert {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	assert.NoError(t, err)
	tpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-48 * time.Hour),
		NotAfter:              notAfter,
		BasicConstraintsValid: true,
		IsCA:                  strings.HasPrefix(name, "ca"),
	}
	parent, signer := tpl, key
	if ca != nil {
		parent, signer = ca.crt, ca.key
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, parent, &key.PublicKey, signer)
	assert.NoError(t, err)
	crt, err := x509.ParseCertificate(der)
	assert.NoError(t, err)
	return testCert{der, key, crt}
}

func TestPinnedFingerprint(t *testing.T) {
	later, before := time.Now().Add(time.Hour), time.Now().Add(-time.Hour)
	ca := newTestCert(t, "ca", nil, later)
	otherCA := newTestCert(t, "ca", nil, later)
	leaf := newTestCert(t, "manager", &ca, later)
	expired := newTestCert(t, "manager", &ca, before)
	selfSigned := newTestCert(t, "manager", nil, later)
	fake := newTestCert(t, "manager", &otherCA, later)

	for _, tc := range []struct {
		name        string
		leaf        testCert
		ca          *testCert
		fingerprint string
		ok          bool
	}{
		{"CA", leaf, &ca, ca.fingerprint(), true},
		{"certificate", leaf, &ca, leaf.fingerprint(), true},
		{"self-signed certificate", selfSigned, nil, strings.ToUpper(selfSigned.fingerprint()), true},
		{"other fingerprint", leaf, &ca, otherCA.fingerprint(), false},
		{"expired certificate of the CA", expired, &ca, ca.fingerprint(), false},
		{"expired certificate", expired, &ca, expired.fingerprint(), false},
		{"the CA is sent but it did not sign", fake, &ca, ca.fingerprint(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				registeredHandlerFunc(w, r)
			}))
			chain := [][]byte{tc.leaf.der}
			if tc.ca != nil {
				chain = append(chain, tc.ca.der)
			}
			server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: chain, PrivateKey: tc.leaf.key}}}
			server.StartTLS()
			defer server.Close()

			client := NewAPIClient(APIClientConfig{
				URL: server.URL, Hash: "hash", Cpus: 1, Memory: 1, DeviceType: 1,
				Insecure: true, Fingerprint: tc.fingerprint, // The fingerprint wins
			})
			_, err := client.Register()
			if tc.ok {
				assert.NoError(t, err)
				assert.Equal(t, 1, requests)
			} else {
				assert.Error(t, err)
				assert.Equal(t, 0, requests)
			}
		})
	}
}

func TestInvalidFingerprint(t *testing.T) {
	for _, text := range []string{"abcd", strings.Repeat("z", 64), strings.Repeat("a", 66)} {
		_, err := parseFingerprint(text)
		assert.Error(t, err)
		assert.Nil(t, NewAPIClient(APIClientConfig{
			URL: "https://localhost", Hash: "hash", Cpus: 1, Memory: 1, DeviceType: 1, Fingerprint: text,
		}))
	}
}

func TestSaveCA(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status": "claimed", "cert": "c", "nodename": "n", "manager_ca": "A\nB\n"}`))
	}))
	defer server.Close()
	client := NewAPIClient(APIClientConfig{URL: server.URL, Hash: "hash", Cpus: 1, Memory: 1, DeviceType: 1})
	assert.NoError(t, client.Verify("uuid"))

	path := filepath.Join(t.TempDir(), "trusted_certs", "ca.crt")
	assert.NoError(t, saveCA(path, client.GetCA()))
	content, err := os.ReadFile(path)
	assert.NoError(t, err)
	assert.Equal(t, "A\nB\n", string(content))

	// Older manager: the CA of the previous registration is not kept
	assert.NoError(t, saveCA(path, ""))
	_, err = os.Stat(path)
	assert.True(t, os.IsNotExist(err))
	assert.NoError(t, saveCA(path, ""))
}

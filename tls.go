package main

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// parseFingerprint accepts the 64 hexadecimal digits with or without colons.
func parseFingerprint(text string) (fp [sha256.Size]byte, err error) {
	raw, err := hex.DecodeString(strings.Replace(strings.TrimSpace(text), ":", "", -1))
	if err != nil || len(raw) != sha256.Size {
		return fp, fmt.Errorf("invalid SHA-256 fingerprint: %q", text)
	}
	copy(fp[:], raw)
	return fp, nil
}

// pinnedTLSConfig only accepts the certificate of the fingerprint, or the ones
// signed by the CA of the fingerprint. The name of the certificate is not
// checked, because the sensors usually connect to an IP address.
func pinnedTLSConfig(fingerprint string) (*tls.Config, error) {
	fp, err := parseFingerprint(fingerprint)
	if err != nil {
		return nil, err
	}

	return &tls.Config{
		InsecureSkipVerify: true, // VerifyConnection replaces the default verification
		VerifyConnection: func(state tls.ConnectionState) error {
			return verifyPinned(state.PeerCertificates, fp)
		},
	}, nil
}

func verifyPinned(chain []*x509.Certificate, fp [sha256.Size]byte) error {
	if len(chain) == 0 {
		return errors.New("the server did not send a certificate")
	}

	leaf := chain[0]
	if sha256.Sum256(leaf.Raw) == fp {
		if now := time.Now(); now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) {
			return errors.New("the certificate of the server is expired or not valid yet")
		}
		return nil
	}

	for _, crt := range chain[1:] {
		if sha256.Sum256(crt.Raw) != fp {
			continue
		}
		roots, intermediates := x509.NewCertPool(), x509.NewCertPool()
		roots.AddCert(crt)
		for _, other := range chain[1:] {
			intermediates.AddCert(other)
		}
		_, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: intermediates})
		return err
	}
	return errors.New("the certificate of the server does not match the fingerprint")
}

// saveCA stores the CA of the manager. Without a CA it deletes the one of a
// previous registration.
func saveCA(path, ca string) error {
	if len(ca) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(ca), 0644)
}

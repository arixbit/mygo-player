package player

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAndroidSystemRoots(t *testing.T) {
	// Deterministic self-signed test roots with distinct subjects and keys.
	certificate := func(id byte) []byte {
		t.Helper()
		key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{id}, ed25519.SeedSize))
		ca := &x509.Certificate{
			SerialNumber:          big.NewInt(int64(id)),
			Subject:               pkix.Name{CommonName: string([]byte{id})},
			NotBefore:             time.Unix(0, 0),
			NotAfter:              time.Unix(2_000_000_000, 0),
			IsCA:                  true,
			BasicConstraintsValid: true,
			KeyUsage:              x509.KeyUsageCertSign,
		}
		der, err := x509.CreateCertificate(rand.Reader, ca, ca, key.Public(), key)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	}
	active, old := certificate('A'), certificate('L')
	for _, tc := range []struct {
		name         string
		apex, legacy []byte // nil means missing directory, empty slice means empty directory
		want         []byte // nil means loading must fail
	}{
		{"active store only", active, old, active},
		{"pre-APEX Android", nil, old, old},
		{"empty APEX", []byte{}, old, old},
		{"invalid active store", []byte("invalid"), old, nil},
		{"no system roots", nil, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			for dir, cert := range map[string][]byte{"apex": tc.apex, "legacy": tc.legacy} {
				if cert == nil {
					continue
				}
				if err := os.Mkdir(filepath.Join(tmp, dir), 0700); err != nil {
					t.Fatal(err)
				}
				if len(cert) > 0 {
					if err := os.WriteFile(filepath.Join(tmp, dir, "deadbeef.0"), cert, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			got, err := androidSystemRoots(filepath.Join(tmp, "apex"), filepath.Join(tmp, "legacy"))
			if tc.want == nil {
				if err == nil {
					t.Fatal("accepted an unusable trust store")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := x509.NewCertPool()
			want.AppendCertsFromPEM(tc.want)
			if !got.Equal(want) {
				t.Error("loaded roots differ from the selected system store")
			}
		})
	}
}

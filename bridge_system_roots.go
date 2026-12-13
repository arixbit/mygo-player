package player

import (
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// New Android versions update the active root store through Conscrypt APEX.
// Combining both stores could trust certificates retired from the active one.
func androidSystemRoots(apex, legacy string) (*x509.CertPool, error) {
	for _, dir := range []string{apex, legacy} {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("player: read Android CA directory: %w", err)
		}
		roots := x509.NewCertPool()
		found := false
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			file := filepath.Join(dir, entry.Name())
			pem, err := os.ReadFile(file)
			if err != nil {
				return nil, fmt.Errorf("player: read Android CA: %w", err)
			}
			if roots.AppendCertsFromPEM(pem) {
				found = true
			}
		}
		if found {
			return roots, nil
		}
		if len(entries) > 0 {
			return nil, fmt.Errorf("player: no usable Android system CA in %s", dir)
		}
	}
	return nil, errors.New("player: Android system CA store is missing or empty")
}

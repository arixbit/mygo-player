package player

import (
	"crypto/tls"
	"net/http"
)

func configureBridgeTLS(tr *http.Transport) error {
	roots, err := androidSystemRoots("/apex/com.android.conscrypt/cacerts", "/system/etc/security/cacerts")
	if err != nil {
		return err
	}
	tr.TLSClientConfig = &tls.Config{RootCAs: roots}
	return nil
}

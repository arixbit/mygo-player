//go:build !android

package player

import "net/http"

func configureBridgeTLS(_ *http.Transport) error { return nil }

//go:build e2e

package main

import (
	"crypto/x509"
	"fmt"
	"os"

	"github.com/srliao/snzbd/internal/usenet"
)

// poolOptions trusts fakenntp's self-signed certificate in the e2e build.
// The release build never compiles this file or reads this variable, and
// macOS ignores SSL_CERT_FILE, so the suite cannot use that instead.
func poolOptions() []usenet.Option {
	path := os.Getenv("SNZBD_E2E_ROOT_CA")
	if path == "" {
		return nil
	}
	pem, err := os.ReadFile(path)
	if err != nil {
		panic(fmt.Sprintf("SNZBD_E2E_ROOT_CA: %v", err))
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		panic("SNZBD_E2E_ROOT_CA: no certificate")
	}
	return []usenet.Option{usenet.WithRootCAs(roots)}
}

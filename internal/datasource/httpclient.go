package datasource

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"os"
	"strings"
	"time"
)

// NewHTTPClient returns an http.Client with full TLS verification that also honors the
// standard SSL_CERT_FILE environment variable (matching curl/Python/Node on macOS where
// Go's Security.framework verifier does not automatically merge SSL_CERT_FILE).
func NewHTTPClient(timeout time.Duration) *http.Client {
	certFile := strings.TrimSpace(os.Getenv("SSL_CERT_FILE"))
	if certFile == "" {
		return &http.Client{Timeout: timeout}
	}
	pemBytes, err := os.ReadFile(certFile)
	if err != nil || len(pemBytes) == 0 {
		return &http.Client{Timeout: timeout}
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pemBytes) {
		return &http.Client{Timeout: timeout}
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{
		RootCAs:    pool,
		MinVersion: tls.VersionTLS12,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
	}
}

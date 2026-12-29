//go:build !mockexa

package main

import (
	"crypto/x509"
	"errors"
	"os"
)

const (
	exaURL     = "https://api.exa.ai"
	listenAddr = ":8080"
	// rootsFile comes with the base image (see Dockerfile).
	rootsFile = "/etc/ssl/certs/ca-certificates.crt"
)

// newUpstream is where queries go and which certificates prove it. None of it
// can be configured: whoever starts the image chooses its environment, and
// must not be able to send the queries elsewhere. Only a build with the tag
// mockexa can (upstream_mockexa.go).
func newUpstream(func(string) string) (upstream, error) {
	roots, err := readRoots(rootsFile)
	if err != nil {
		return upstream{}, err
	}
	return upstream{exaURL: exaURL, roots: roots, listenAddr: listenAddr}, nil
}

// readRoots reads the root certificates in file. Left to itself, Go would take
// them from wherever SSL_CERT_FILE and SSL_CERT_DIR point.
func readRoots(file string) (*x509.CertPool, error) {
	pem, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, errors.New("no root certificates in " + file)
	}
	return roots, nil
}

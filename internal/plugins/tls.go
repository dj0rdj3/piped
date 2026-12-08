package plugins

import (
	"crypto/x509"

	"piped/internal/config"
)

// trustedRoots adds operator-owned trust anchors. Guest input cannot select a
// file or replace system roots. Certificate chain and hostname checks stay on.
func trustedRoots(filename string) (*x509.CertPool, error) {
	if filename == "" {
		return nil, nil
	}
	data, err := config.ReadPluginCAFile(filename)
	if err != nil {
		return nil, err
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		return nil, err
	}
	// ReadPluginCAFile has already validated these immutable PEM bytes.
	roots.AppendCertsFromPEM(data)
	return roots, nil
}

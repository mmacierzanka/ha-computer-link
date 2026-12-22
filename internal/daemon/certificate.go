package daemon

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxPEMSize = 1 << 20

// problem is the error shape shared by API errors and listener.error.
type problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func checkPaths(https httpsSettings) *problem {
	for _, path := range []string{https.CertFile, https.KeyFile} {
		if path == "" && https.Enabled {
			return &problem{"certificate_missing", "HTTPS needs both a certificate file and a key file"}
		}
		if path != "" && !filepath.IsAbs(path) {
			return &problem{"certificate_missing", fmt.Sprintf("%q is not an absolute path", path)}
		}
	}
	return nil
}

func loadCertificate(https httpsSettings, now time.Time) (*tls.Certificate, *problem) {
	if p := checkPaths(https); p != nil {
		return nil, p
	}
	certPEM, err := readPEM(https.CertFile)
	if err != nil {
		return nil, &problem{"certificate_unreadable", err.Error()}
	}
	keyPEM, err := readPEM(https.KeyFile)
	if err != nil {
		return nil, &problem{"key_unreadable", err.Error()}
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		// crypto/tls has no typed error for this; the tests pin the wording.
		if strings.Contains(err.Error(), "does not match") {
			return nil, &problem{"key_mismatch", err.Error()}
		}
		return nil, &problem{"certificate_invalid", err.Error()}
	}
	if now.Before(cert.Leaf.NotBefore) || now.After(cert.Leaf.NotAfter) {
		return nil, &problem{"certificate_expired", fmt.Sprintf("the certificate is valid from %s to %s",
			cert.Leaf.NotBefore.UTC().Format(time.RFC3339), cert.Leaf.NotAfter.UTC().Format(time.RFC3339))}
	}
	return &cert, nil
}

// readPEM refuses anything that could block or never end, such as a pipe or a device.
func readPEM(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxPEMSize+1))
	if err == nil && len(data) > maxPEMSize {
		err = errors.New(path + " is too large")
	}
	return data, err
}

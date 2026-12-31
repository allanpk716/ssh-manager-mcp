// Package joinaddress handles the human-copyable string that combines a
// center machine address with its certificate fingerprint.
package joinaddress

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

const defaultPort = "7878"

// ErrMissingFingerprint means the input contains an address but no
// certificate fingerprint. Callers must not fall back to unverified pairing.
var ErrMissingFingerprint = errors.New("join address has no certificate fingerprint")

// Address is the parsed join address. URL is always normalized to
// https://host:port; Fingerprint is always sha256:<64 hexadecimal characters>.
type Address struct {
	URL         string
	Fingerprint string
}

// Parse accepts leading and trailing spaces, adds https:// and port 7878 when
// they are omitted, and requires a sha256 fragment.
func Parse(value string) (Address, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return Address{}, errors.New("join address is empty")
	}
	if !strings.Contains(value, "://") {
		value = "https://" + value
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return Address{}, fmt.Errorf("parse join address: %w", err)
	}
	fingerprint := strings.TrimPrefix(parsed.Fragment, "sha256:")
	if parsed.Fragment == "" || fingerprint == parsed.Fragment {
		return Address{}, ErrMissingFingerprint
	}
	if !isSHA256(fingerprint) {
		return Address{}, fmt.Errorf("certificate fingerprint is not sha256:<64 hexadecimal characters>: %q", fingerprint)
	}
	parsed.Fragment = ""
	parsed.RawFragment = ""
	if parsed.Scheme != "https" {
		return Address{}, fmt.Errorf("join address must use https, got %q", parsed.Scheme)
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return Address{}, fmt.Errorf("join address must not contain a path: %q", parsed.Path)
	}
	if parsed.RawQuery != "" {
		return Address{}, fmt.Errorf("join address must not contain a query: %q", parsed.RawQuery)
	}
	parsed.RawQuery = ""
	parsed.Path = ""
	parsed.RawPath = ""
	if parsed.Port() == "" {
		parsed.Host = net.JoinHostPort(parsed.Hostname(), defaultPort)
	}
	if parsed.Port() == "" || parsed.Hostname() == "" {
		return Address{}, errors.New("join address has no host")
	}
	return Address{URL: parsed.String(), Fingerprint: "sha256:" + fingerprint}, nil
}

// Format combines an address and fingerprint into one copyable string.
func Format(rawURL, fingerprint string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL != "" && !strings.Contains(rawURL, "://") {
		rawURL = "https://" + rawURL
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Hostname() == "" {
		return ""
	}
	if parsed.Port() == "" {
		parsed.Host = net.JoinHostPort(parsed.Hostname(), defaultPort)
	}
	parsed.Fragment = ""
	parsed.RawFragment = ""
	parsed.RawQuery = ""
	parsed.Path = ""
	parsed.RawPath = ""
	fingerprint = strings.TrimSpace(fingerprint)
	if !strings.HasPrefix(fingerprint, "sha256:") {
		fingerprint = "sha256:" + fingerprint
	}
	return parsed.String() + "#" + fingerprint
}

func isSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, character := range value {
		if !((character >= '0' && character <= '9') ||
			(character >= 'a' && character <= 'f') ||
			(character >= 'A' && character <= 'F')) {
			return false
		}
	}
	return true
}

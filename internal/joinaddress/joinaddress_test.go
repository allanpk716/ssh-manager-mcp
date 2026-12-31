package joinaddress

import (
	"errors"
	"strings"
	"testing"
)

func TestParseNormalizesAddressAndKeepsFingerprint(t *testing.T) {
	got, err := Parse("  192.168.50.5#sha256:" + strings.Repeat("a", 64) + "  ")
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if got.URL != "https://192.168.50.5:7878" {
		t.Fatalf("URL = %q", got.URL)
	}
	if got.Fingerprint != "sha256:"+strings.Repeat("a", 64) {
		t.Fatalf("fingerprint = %q", got.Fingerprint)
	}
}

func TestParseAcceptsHTTPSAndIPv6(t *testing.T) {
	fingerprint := "sha256:" + strings.Repeat("0123456789abcdef", 4)
	got, err := Parse("https://[2001:db8::1]:9000#" + fingerprint)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if got.URL != "https://[2001:db8::1]:9000" || got.Fingerprint != fingerprint {
		t.Fatalf("got %#v", got)
	}
}

func TestParseRejectsMissingOrInvalidFingerprint(t *testing.T) {
	if _, err := Parse("https://192.168.50.5:7878"); !errors.Is(err, ErrMissingFingerprint) {
		t.Fatalf("missing fingerprint error = %v", err)
	}
	if _, err := Parse("192.168.50.5#sha256:abc"); err == nil ||
		!strings.Contains(err.Error(), "sha256:<64 hexadecimal characters>") {
		t.Fatalf("invalid fingerprint error = %v", err)
	}
	if _, err := Parse("http://192.168.50.5#sha256:" + strings.Repeat("a", 64)); err == nil ||
		!strings.Contains(err.Error(), "https") {
		t.Fatalf("plain HTTP error = %v", err)
	}
	if _, err := Parse("https://192.168.50.5?x=1#sha256:" + strings.Repeat("a", 64)); err == nil ||
		!strings.Contains(err.Error(), "query") {
		t.Fatalf("query error = %v", err)
	}
}

func TestFormatProducesCompleteAddress(t *testing.T) {
	fingerprint := strings.Repeat("b", 64)
	got := Format("192.168.50.5", fingerprint)
	want := "https://192.168.50.5:7878#sha256:" + fingerprint
	if got != want {
		t.Fatalf("Format = %q, want %q", got, want)
	}
}

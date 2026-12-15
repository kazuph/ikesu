package weblink

import (
	"net/url"
	"strings"
	"testing"
	"unicode"
)

// Valid guards which links ikesu hands to the OS opener (open / xdg-open),
// including links that arrive from a remote machine. These cases pin the
// current policy: only http and https with a host.
func TestValidAcceptsOnlyHTTPAndHTTPSWithHost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw  string
		want bool
	}{
		{"https://example.com", true},
		{"http://example.com/path?q=1#f", true},
		{"HTTPS://Example.com/a", true}, // scheme case does not matter
		{"HtTp://example.com", true},
		{"https://[::1]:8080/", true},
		{"", false},
		{"http://", false},
		{"https:///path", false},
		{"//example.com", false},
		{"example.com", false},
		{"file:///etc/passwd", false},
		{"FILE:///etc/passwd", false},
		{"javascript:alert(1)", false},
		{"JavaScript:alert(1)", false},
		{"javascript://example.com/%0aalert(1)", false},
		{"data:text/html,<b>x</b>", false},
		{"data:text/html;base64,PGI+", false},
		{"vbscript:x", false},
		{"ftp://example.com", false},
		{"mailto:a@example.com", false},
		{"https://exa mple.com", false},
		{" https://example.com", false},
		{"https://example.com/\x00", false},
		{"https://example.com/\n", false},
		{"https://example.com/\t", false},
		{"https://example.com/\x7f", false},
		{"https://example.com/\u0085", false},
		{"https://example.com/a\"b", false},
		{"https://example.com/<x>", false},
		{"https://example.com/a\\b", false},
		{"https://example.com/`x`", false},
		// Current behavior worth a policy decision (reported, not changed):
		{"https://example.com/\u202e", true},        // bidi override is a format char, not a control
		{"https://example.com@evil.example/", true}, // userinfo can disguise the real host
	} {
		if got := Valid(tc.raw); got != tc.want {
			t.Errorf("Valid(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestOpenRejectsInvalidLinkWithoutStartingAProcess(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"javascript:alert(1)", "file:///etc/passwd", "data:,x", ""} {
		if err := Open(raw); err == nil {
			t.Fatalf("Open(%q) succeeded", raw)
		}
	}
}

// FuzzValid: anything Valid accepts is an http(s) URL with a host and no
// control, space or quoting characters.
func FuzzValid(f *testing.F) {
	for _, seed := range []string{"https://example.com", "HTTP://a", "javascript:alert(1)", "data:,x", "file:///x", "https://a/\u202e", "https://a@b/"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if !Valid(raw) {
			return
		}
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("Valid accepted an unparsable URL %q: %v", raw, err)
		}
		if s := strings.ToLower(u.Scheme); s != "http" && s != "https" {
			t.Fatalf("Valid accepted scheme %q in %q", u.Scheme, raw)
		}
		if u.Hostname() == "" {
			t.Fatalf("Valid accepted %q without a host", raw)
		}
		if strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) || strings.ContainsAny(raw, "\\<>\"`") {
			t.Fatalf("Valid accepted %q with a control, space or quoting character", raw)
		}
	})
}

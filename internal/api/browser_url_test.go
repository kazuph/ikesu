package api

import (
	"net/url"
	"strings"
	"testing"
)

// These cases pin the current NormalizeBrowserURL behavior used by
// `ikesu browser open/url` and the browser API. Only http, https and file
// URLs come out; which schemes are allowed is a policy decision and is not
// changed here.
func TestNormalizeBrowserURLCurrentBehavior(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw, want string
		err       bool
	}{
		{"", "", false},
		{"   ", "", false},
		{"https://example.com", "https://example.com", false},
		{" https://example.com\n", "https://example.com", false},
		{"HTTPS://Example.com/a", "HTTPS://Example.com/a", false}, // scheme case kept as typed
		{"HtTp://example.com", "HtTp://example.com", false},
		{"example.com", "https://example.com", false},
		{"localhost:3000", "http://localhost:3000", false},
		{"127.0.0.1:8080/x", "http://127.0.0.1:8080/x", false},
		{"/tmp/a/../b", "file:///tmp/b", false},
		{"file:///etc/hosts", "file:///etc/hosts", false},
		{"FILE:///etc/hosts", "FILE:///etc/hosts", false},
		{"file:///", "file:///", false},
		{"http://", "", true},
		{"https:///path", "", true},
		{"file://", "", true},
		{"javascript:alert(1)", "", true},
		{"JavaScript:alert(1)", "", true},
		{"vbscript:x", "", true},
		{"data:text/html,<b>x</b>", "", true},
		{"data:text/html;base64,PGI+", "", true},
		{"https://exa mple.com", "", true},
		{"https://example.com/\x00", "", true},
		// Current behavior worth a policy decision (reported, not changed):
		{"javascript://example.com/%0aalert(1)", "https://javascript://example.com/%0aalert(1)", false},
		{"ftp://example.com", "https://ftp://example.com", false},
		{"mailto:a@example.com", "https://mailto:a@example.com", false},
		{"//example.com", "file:///example.com", false},
	} {
		got, err := NormalizeBrowserURL(tc.raw)
		if (err != nil) != tc.err || got != tc.want {
			t.Errorf("NormalizeBrowserURL(%q) = %q, %v; want %q, error=%v", tc.raw, got, err, tc.want, tc.err)
		}
	}
}

// FuzzNormalizeBrowserURL: never panics; a result is empty only for blank
// input, parses as http, https or file, and normalizing it again keeps it.
func FuzzNormalizeBrowserURL(f *testing.F) {
	for _, seed := range []string{"https://example.com", "example.com", "localhost:1", "/a/../b", "file:///x", "javascript:alert(1)", "data:,x", "ftp://x", "//x", " HTTP://A "} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		out, err := NormalizeBrowserURL(raw)
		if err != nil {
			return
		}
		if out == "" {
			if strings.TrimSpace(raw) != "" {
				t.Fatalf("non-blank %q normalized to empty", raw)
			}
			return
		}
		u, perr := url.Parse(out)
		if perr != nil {
			t.Fatalf("%q normalized to unparsable %q: %v", raw, out, perr)
		}
		switch strings.ToLower(u.Scheme) {
		case "http", "https":
			if u.Hostname() == "" {
				t.Fatalf("%q normalized to %q without a host", raw, out)
			}
		case "file":
			if u.Path == "" {
				t.Fatalf("%q normalized to %q without a path", raw, out)
			}
		default:
			t.Fatalf("%q normalized to scheme %q (%q)", raw, u.Scheme, out)
		}
		again, err := NormalizeBrowserURL(out)
		if err != nil || again != out {
			t.Fatalf("not idempotent: %q -> %q -> %q, %v", raw, out, again, err)
		}
	})
}

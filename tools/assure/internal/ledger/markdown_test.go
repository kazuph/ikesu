package ledger

import (
	"strings"
	"testing"
)

func TestMarkdownSummarizesDiscardedResultsAndDiagnostics(t *testing.T) {
	s := Scan{
		module: "example",
		Ledger: Ledger{
			EscapeHatches: []Entry{{Kind: "panic", Path: "internal/alpha/main.go", Decl: "run", Ordinal: 1, Text: "keep panic reason"}},
			DiscardedErrors: map[string][]Entry{
				"all":          {{Path: "internal/alpha/main.go", Text: "standaloneDiscard()"}},
				"linux/amd64":  {{Path: "internal/alpha/main.go", Text: "typedDiscard()"}, {Path: "internal/alpha/helper.go"}},
				"darwin/arm64": {{Path: "internal/alpha/main.go"}, {Path: "internal/beta/main.go"}},
			},
			Ratchet: map[string][]Finding{
				"linux/amd64": {
					{Package: "example/internal/alpha", Fingerprint: "first-fingerprint", Count: 3, Message: "detailed diagnosis"},
					{Package: "example/internal/alpha", Fingerprint: "second-fingerprint", Count: 2},
				},
				"darwin/arm64": {{Package: "example/internal/beta", Count: 4}},
			},
		},
	}
	markdown := string(s.Markdown())
	for _, want := range []string{
		"keep panic reason",
		"| example/internal/alpha | 1 | 2 | 2 | 5 | 1 | 0 | 0 |\n| example/internal/beta | 0 | 0 | 0 | 0 | 1 | 1 | 4 |",
		"| 合計 | 1 | 2 | 2 | 5 | 2 | 1 | 4 |",
	} {
		if !strings.Contains(markdown, want) {
			t.Errorf("summary is missing %q\n%s", want, markdown)
		}
	}
	for _, detail := range []string{"standaloneDiscard()", "typedDiscard()", "first-fingerprint", "detailed diagnosis"} {
		if strings.Contains(markdown, detail) {
			t.Errorf("summary exposed raw detail %q", detail)
		}
	}
}

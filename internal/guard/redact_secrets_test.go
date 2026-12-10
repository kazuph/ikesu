package guard

import "testing"

// A shell word can mix quoted and unquoted parts. The whole word is the value,
// so masking it once must leave nothing for a second pass to find.
func TestRedactSecretsMasksWholeShellWord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ in, want string }{
		{`KEY='x'y`, `KEY=***`},
		{`KEY=""0`, `KEY=***`},
		{`API_TOKEN="a b"'c'd; ls`, `API_TOKEN=***; ls`},
		{`PASSWORD=plain next`, `PASSWORD=*** next`},
		{`KEY="unterminated`, `KEY="unterminated`},
		{`KEY="$HOME"`, `KEY="$HOME"`},
		// KEY= inside a quoted argument ends at its closing quote, so the
		// commands after it stay in the record.
		{`echo "TOKEN=abc"; rm -rf /; echo "done"`, `echo "TOKEN=***"; rm -rf /; echo "done"`},
		{`curl -H "X-API_KEY=abc" https://e.com -d "payload here"`, `curl -H "X-API_KEY=***" https://e.com -d "payload here"`},
		{"export \"API_KEY=abc\"\nrm -rf /tmp/x\necho \"ok\"", "export \"API_KEY=***\"\nrm -rf /tmp/x\necho \"ok\""},
		{`echo 'PASSWORD=pw' "next"`, `echo 'PASSWORD=***' "next"`},
		{`echo "it's" KEY='x'y`, `echo "it's" KEY=***`},
	} {
		once := RedactSecrets(tc.in)
		if once != tc.want {
			t.Errorf("RedactSecrets(%q) = %q, want %q", tc.in, once, tc.want)
		}
		if twice := RedactSecrets(once); twice != once {
			t.Errorf("RedactSecrets is not stable on %q: %q then %q", tc.in, once, twice)
		}
	}
}

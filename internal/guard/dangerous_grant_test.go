package guard

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

// Every approval in a space offers 任せる, a dangerous one for 30 minutes at
// most, and what the AI reads never says so (owner, 2026-12-25).
func TestDangerousGrant(t *testing.T) {
	root, env := tierAuthorizeRoot(t)
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	env["AI_GUARD_REQUEST_REASON"] = "隔離したファイルで確認する"
	i := Input{Cwd: dir, Env: env, SpaceIdentity: &api.GuardIdentityResult{Match: true, WorkspaceID: "w1", WorkspaceGeneration: "g"}}
	now := time.Now()
	for _, line := range []string{
		"rm -rf /etc/example", "mv /etc/example /etc/other", `rm -rf "$UNKNOWN"`, "trap : DEBUG", "source ./opaque.sh",
		"aws s3 rm s3://b/k", "npx wrangler deploy --env production", "git push --force origin main", "dd if=/dev/zero of=/dev/example",
	} {
		_, v, _ := lineVerdict(Config{}, i, line)
		if v.Decision != "ask" {
			continue // blocked outright: nobody is asked
		}
		var classes []string
		var out bytes.Buffer
		answer := api.GuardSpace30m
		await := func(p api.DecisionCreateParams, _ time.Duration) (api.Decision, error) {
			classes = p.GuardGrantClasses
			if !slices.ContainsFunc(p.Options, func(o api.DecisionOption) bool { return o.ID == answer }) {
				t.Errorf("%s: no 任せる: %+v", line, p.Options)
			}
			if p.Origin.NoGrantReason != "" || strings.Contains(p.Title, "任せる") {
				t.Errorf("%s: says it cannot be left alone: %q %q", line, p.Title, p.Origin.NoGrantReason)
			}
			return api.Decision{DecisionID: "d", Status: "answered", Options: p.Options, Answer: &api.DecisionAnswer{OptionID: &answer}}, nil
		}
		if !AuthorizeLine(Config{}, root, i, line, &out, await) {
			t.Errorf("%s: refused after 任せる: %s", line, &out)
		}
		if out.Len() != 0 {
			t.Errorf("%s: the AI was told something: %s", line, &out)
		}
		granted := i
		grant := func(prefix string, left time.Duration) {
			identity := *i.SpaceIdentity
			identity.SpaceGrants = nil
			for _, class := range classes {
				identity.SpaceGrants = append(identity.SpaceGrants, api.GuardSpaceGrant{Class: prefix + class, Expires: now.Add(left)})
			}
			granted.SpaceIdentity = &identity
		}
		asked := false
		ask := func(p api.DecisionCreateParams, _ time.Duration) (api.Decision, error) {
			asked = true
			return api.Decision{Status: "cancelled"}, nil
		}
		grant("", 20*time.Minute)
		if !AuthorizeLine(Config{}, root, granted, line, &out, ask) || asked || out.Len() != 0 {
			t.Errorf("%s: asked again within the granted time (output %q)", line, &out)
		}
		for name, set := range map[string]func(){
			"expired":  func() { grant("", -time.Second) },
			"too long": func() { grant("", time.Hour) },
			"another":  func() { grant("x", 20*time.Minute) },
		} {
			asked = false
			set()
			if AuthorizeLine(Config{}, root, granted, line, &bytes.Buffer{}, ask) || !asked {
				t.Errorf("%s: passed on a grant that is %s", line, name)
			}
		}
	}
	// What is delegated is what the choice names.
	script := filepath.Join(dir, "danger.sh")
	if err := os.WriteFile(script, []byte("curl -X POST https://example.invalid/x\naws --profile p s3 rm s3://b/k\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for line, want := range map[string][]string{
		"bash " + script:                {"l3.shell-script"},
		"find . -exec ./unknown {} ';'": {"l3.delegate"},
		"trap : DEBUG":                  {"l3.guard-boundary"},
		"rm -rf /etc/example":           {"l3.rm-paths"},
	} {
		in, v, _ := lineVerdict(Config{}, i, line)
		if got := spaceClasses(in, v, Marker{}); !slices.Equal(got, want) {
			t.Errorf("%s: classes %v want %v (tier %d %s)", line, got, want, v.Tier, v.Rule)
		}
	}
	for _, class := range []string{api.GuardShortClass("rm-paths"), api.GuardShortClass("guard-boundary"), api.GuardShortClass(strings.Repeat("x", 99))} {
		if !api.GuardGrantClass(class) || api.GuardSpaceDurationAllowed([]string{"mv", class}, time.Hour) || !api.GuardSpaceDurationAllowed([]string{class}, 30*time.Minute) {
			t.Errorf("class %q is not limited to 30 minutes", class)
		}
	}
}

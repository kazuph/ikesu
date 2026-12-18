package guard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewedCloudOptionOperands(t *testing.T) {
	runTierCases(t, []tierCase{
		{line: "helm --burst-limit 100 list", decision: "deny", rule: "target-required"},
		{line: "helm --qps 20 list", decision: "deny", rule: "target-required"},
		{line: "helm --qps=20 list", decision: "deny", rule: "target-required"},
		{line: "helm --future-option 20 list", decision: "deny", rule: "target-required"},
		{line: "helm --future-option 20 repo list", decision: "deny", rule: "target-required"},
		{line: "kubectl create configmap demo --from-literal --context=dev", decision: "deny", rule: "target-required"},
		{line: "kubectl --future-option --context=dev get pods", decision: "deny", rule: "target-required"},
		{line: "kubectl --as --help get pods", decision: "deny", rule: "target-required"},
		allowLine("helm --burst-limit=100 --kube-context dev list"),
		allowLine("helm --debug list --kube-context=dev"),
		allowLine("kubectl --context dev create configmap demo --from-literal=name=value"),
		allowLine("kubectl create configmap demo --from-literal name=value --context=dev"),
	})
}

func TestReviewedCloudPackageRunners(t *testing.T) {
	var cases []tierCase
	for _, runner := range []string{"npm exec --package=wrangler -- wrangler", "npm exec --package wrangler -- wrangler", "pnpm dlx wrangler", "bunx --package wrangler wrangler", "npx --package wrangler -- wrangler"} {
		body := runner + " d1 execute db"
		cases = append(cases,
			tierCase{line: body + " --remote --command 'UPDATE t SET x=1'", decision: "deny", rule: "target-required"},
			askCase(body+" --remote --env live --command 'UPDATE t SET x=1'", "d1-sql-write", TierL3, ""),
			allowLine(body+" --local --command 'UPDATE t SET x=1'"),
		)
	}
	cases = append(cases,
		tierCase{line: "npx firebase-tools deploy", decision: "deny", rule: "target-required"},
		tierCase{line: "npm exec --package=firebase-tools -- firebase deploy", decision: "deny", rule: "target-required"},
		askCase("npx firebase-tools deploy --project dev", "danger-word-line", TierL3, ""),
		allowLine("npm exec --package wrangler -- echo wrangler d1 execute db"),
	)
	runTierCases(t, cases)
}

func TestReviewedCloudEnvAndChildShell(t *testing.T) {
	runTierCases(t, []tierCase{
		{line: "env -- FOO=x /opt/homebrew/bin/aws s3 ls", decision: "deny", rule: "target-required"},
		{line: "env -- TF_WORKSPACE=dev tofu apply", decision: "deny", rule: "target-required"},
		{line: "env -i sh -c 'aws s3 ls'", decision: "deny", rule: "target-required"},
		{line: "env -u BASH_ENV bash -c 'echo deploy; kubectl get pods'", decision: "deny", rule: "target-required"},
		askCase("env -i sh -c 'aws --profile dev s3 ls'", "shell-line", TierL3, ""),
		askCase("env -i sh -c 'echo ok'", "shell-line", TierL3, ""),
		askCase("env -u BASH_ENV bash -c 'echo ok' 'aws s3 ls'", "shell-line", TierL3, ""),
	})
}

func TestReviewedCloudDisplayOnly(t *testing.T) {
	runTierCases(t, []tierCase{
		allowLine("kubectl --help"),
		allowLine("fly --help"),
		allowLine("heroku --help"),
		allowLine("gcloud compute instances list --help"),
		allowLine("wrangler d1 execute db --help"),
		allowLine("npm exec --package=wrangler -- wrangler d1 execute db -h"),
		{line: "kubectl exec pod -- echo --help", decision: "deny", rule: "target-required"},
		{line: "wrangler --version deploy", decision: "deny", rule: "target-required"},
		{line: "wrangler d1 execute db --command --help", decision: "deny", rule: "target-required"},
	})
}

func TestReviewedAWSLoopback(t *testing.T) {
	runTierCases(t, []tierCase{
		askCase("aws --endpoint-url http://localhost:4566 eks update-kubeconfig --name t", "aws", TierL3, ""),
		askCase("aws --endpoint-url http://localhost:4566 s3 cp s3://b/key ./local", "aws", TierL3, ""),
		{line: "aws --endpoint-url http://localhost:4566 deploy list-applications", decision: "allow", rule: awsEmulatorRule, dest: DestEmulator},
		{line: "aws --endpoint-url http://localhost:4566 s3 ls", decision: "allow", rule: awsEmulatorRule, dest: DestEmulator},
		askCase("aws --endpoint-url http://localhost:4566 deploy list-applications; printf deploy", "danger-word-line", TierL3, ""),
		{line: "printf '%n' HTTPS_PROXY; aws --endpoint-url https://localhost:4566 s3 ls", decision: "deny", rule: "target-required"},
		askCase("aws --endpoint-url http://localhost:4566 deploy list-applications # publish", "danger-word-line", TierL1, ""),
		{line: "aws --endpoint-url http://localhost:4566 deploy list-applications; kubectl get pods", decision: "deny", rule: "target-required"},
		{line: "AWS_ENDPOINT_URL=http://localhost:4566 aws dynamodb list-tables", decision: "deny", rule: "target-required"},
		askCase("AWS_ENDPOINT_URL=http://localhost:4566 aws --profile p dynamodb list-tables", "aws", TierL3, DestUnknown),
	})
}

func TestReviewedAWSProfileAbbreviation(t *testing.T) {
	runTierCases(t, []tierCase{
		{line: "aws --profile team-ro --prof other-ro s3 ls", decision: "deny", rule: "target-required"},
		{line: "aws --pro=other-ro --profile=team-ro s3 ls", decision: "deny", rule: "target-required"},
		{line: "aws --prof team-ro s3 ls", decision: "deny", rule: "target-required"},
		askCase("aws --profile team-ro --prof team-ro s3 ls", "aws", TierL3, DestUnknown),
		askCase("aws --profile team-ro --prof \"$PROFILE\" s3 ls", "aws", TierL3, ""),
		askCase("aws --profile team-ro --prof=\"$PROFILE\" s3 ls", "aws", TierL3, ""),
	})
}

func TestReviewedCloudAuditKinds(t *testing.T) {
	if got := RuleKind(awsEmulatorRule); got != "ローカル" {
		t.Errorf("emulator category = %q", got)
	}
	if got := RuleKind("cloud-target"); got != KindOther {
		t.Errorf("retired category = %q", got)
	}
}

func TestReviewedTerraformWorkspaceShell(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "ikesu")
	guardBinary(t, binary)
	for _, shell := range []string{"/bin/bash", "/bin/zsh"} {
		for _, tool := range []string{"terraform", "tofu"} {
			t.Run(filepath.Base(shell)+"/"+tool, func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				fake := filepath.Join(root, "fakebin")
				if err := os.Mkdir(fake, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(fake, tool), []byte("#!/bin/sh\nprintf 'ran:%s\\n' \"$TF_WORKSPACE\"\n"), 0700); err != nil {
					t.Fatal(err)
				}
				env := prepareGuardOptionsFixture(t, root, binary, shell, "PATH="+fake+":/usr/bin:/bin", "TF_WORKSPACE=inherited")
				for _, tc := range []struct {
					line string
					want string
				}{
					{line: tool + " plan"},
					{line: "TF_WORKSPACE=dev " + tool + " plan", want: "ran:dev"},
					{line: "export TF_WORKSPACE=other\n" + tool + " apply"},
					{line: "TF_WORKSPACE= " + tool + " apply"},
				} {
					err, output := runGuardOptionsScript(t, root, shell, env, nil, tc.line+"\n")
					if tc.want != "" {
						if err != nil || !strings.Contains(output, tc.want) {
							t.Errorf("%q: %v %s", tc.line, err, output)
						}
					} else if err == nil || strings.Contains(output, "ran:") || !strings.Contains(output, "TF_WORKSPACE=<名前>") {
						t.Errorf("%q was not stopped by the workspace rule: %v %s", tc.line, err, output)
					}
				}
			})
		}
	}
}

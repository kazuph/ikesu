package guard

import (
	"path/filepath"
	"strings"
)

type targetRule struct {
	names     []string
	flags     []string
	short     []string
	envAssign []string
	requires  func(args []string) bool
	example   string
}

var targetRules = []targetRule{
	{names: []string{"aws"}, flags: []string{"--profile"}, requires: awsRequiresTarget, example: "aws --profile default s3 ls"},
	{names: []string{"gcloud"}, flags: []string{"--project"}, requires: func(a []string) bool {
		return !has(strings.Fields("auth config components info init help version topic"), arg(a, 0)) &&
			!operation(a, "projects", "list")
	}, example: "gcloud --project dev compute instances list"},
	{names: []string{"bq"}, flags: []string{"--project_id"}, requires: exceptOperations("help version"), example: "bq --project_id dev ls"},
	{names: []string{"wrangler"}, flags: []string{"--env"}, short: []string{"-e"}, requires: exceptOperations("login logout whoami init types docs help dev"), example: "wrangler deploy --env stage"},
	{names: []string{"az"}, flags: []string{"--subscription"}, requires: func(a []string) bool {
		return !has(strings.Fields("login logout version help config extension upgrade find interactive"), arg(a, 0)) &&
			!operation(a, "account", "list") && !operation(a, "account", "show")
	}, example: "az vm list --subscription dev"},
	{names: []string{"kubectl"}, flags: []string{"--context"}, requires: exceptOperations("config completion kustomize plugin help"), example: "kubectl --context kind-test get pods"},
	{names: []string{"helm"}, flags: []string{"--kube-context"}, requires: onlyOperations("install upgrade uninstall delete list ls status rollback get history test"), example: "helm list --kube-context dev"},
	{names: []string{"terraform", "tofu"}, envAssign: []string{"TF_WORKSPACE"}, requires: onlyOperations("plan apply destroy import state refresh output taint untaint console"), example: "TF_WORKSPACE=dev terraform plan"},
	{names: []string{"pulumi"}, flags: []string{"--stack"}, short: []string{"-s"}, requires: onlyOperations("up update preview destroy refresh import cancel state watch config"), example: "pulumi up --stack dev"},
	{names: []string{"firebase"}, flags: []string{"--project"}, short: []string{"-P"}, requires: func(a []string) bool {
		op := arg(a, 0)
		return !has(strings.Fields("logout init help projects:list use"), op) &&
			!strings.HasPrefix(op, "login") && !strings.HasPrefix(op, "emulators:") && !strings.HasPrefix(op, "setup:")
	}, example: "firebase deploy --project dev"},
	{names: []string{"fly", "flyctl"}, flags: []string{"--app"}, short: []string{"-a"}, requires: func(a []string) bool {
		return !has(strings.Fields("auth version help orgs launch platform doctor docs"), arg(a, 0)) &&
			!operation(a, "apps", "list") && !operation(a, "apps", "create")
	}, example: "fly deploy --app my-app-dev"},
	{names: []string{"heroku"}, flags: []string{"--app"}, short: []string{"-a"}, requires: func(a []string) bool {
		op := arg(a, 0)
		return !has(strings.Fields("login logout apps:create version help update"), op) &&
			!(op == "apps" && len(a) == 1) && !strings.HasPrefix(op, "auth:") && !strings.HasPrefix(op, "plugins")
	}, example: "heroku ps --app my-app-dev"},
}

func onlyOperations(names string) func([]string) bool {
	ops := strings.Fields(names)
	return func(a []string) bool { return has(ops, arg(a, 0)) }
}

func exceptOperations(names string) func([]string) bool {
	only := onlyOperations(names)
	return func(a []string) bool { return !only(a) }
}

func operation(a []string, group, name string) bool {
	return arg(a, 0) == group && arg(a, 1) == name
}

func awsRequiresTarget(a []string) bool {
	// In a help invocation, help follows at most the service and operation.
	return len(a) == 0 || len(a) > 3 || a[len(a)-1] != "help"
}

func targetRuleFor(cmd string) *targetRule {
	for index := range targetRules {
		if has(targetRules[index].names, cmd) {
			return &targetRules[index]
		}
	}
	return nil
}

// cloudCommand identifies the executable selected by a supported package
// runner. Runner flags are consumed before inspecting the executable's argv.
func cloudCommand(cmd string, args []string) (string, []string) {
	switch cmd {
	case "npx", "bunx", "pnpx", "pnx", "pnpm", "bun", "npm", "yarn":
		runner := cmd
		args = skipPackageRunnerOptions(runner, args)
		switch runner {
		case "pnpm", "bun", "npm", "yarn":
			subcommand := arg(args, 0)
			if subcommand != "exec" && !(has([]string{"bun", "npm"}, runner) && subcommand == "x") &&
				!(has([]string{"pnpm", "yarn"}, runner) && subcommand == "dlx") &&
				!(runner == "pnpm" && subcommand == "pnx") {
				return cmd, nil
			}
			args = skipPackageRunnerOptions(runner, args[1:])
		}
		if len(args) > 0 && args[0] == "--" {
			args = args[1:]
		}
		if len(args) == 0 {
			return cmd, nil
		}
		name, _, _ := strings.Cut(filepath.Base(args[0]), "@")
		switch name {
		case "wrangler", "firebase":
			return name, args[1:]
		case "firebase-tools":
			return "firebase", args[1:]
		default:
			return cmd, nil
		}
	}
	name, _, _ := strings.Cut(cmd, "@")
	if name == "wrangler" {
		return name, args
	}
	return cmd, args
}

var runnerValueOptions = map[string][]string{
	"npm":  strings.Fields("-w --workspace --userconfig --globalconfig --loglevel --cache --script-shell"),
	"npx":  strings.Fields("-w --workspace --userconfig --globalconfig --loglevel --cache --script-shell"),
	"pnpm": strings.Fields("--filter --filter-prod --workspace-concurrency --resume-from"),
}

var commonRunnerValueOptions = strings.Fields("-p --package --prefix --registry -C --dir --cwd")

func skipPackageRunnerOptions(runner string, args []string) []string {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") && args[0] != "--" {
		name, _, joined := strings.Cut(args[0], "=")
		if name == "-c" || name == "--call" || name == "--shell-mode" {
			return nil // An opaque shell command is not an executable name.
		}
		args = args[1:]
		if !joined && (has(commonRunnerValueOptions, name) || has(runnerValueOptions[runner], name)) {
			if len(args) == 0 || args[0] == "--" {
				return nil
			}
			args = args[1:]
		}
	}
	return args
}

// Value options that can precede an operation or whose operands can look like
// target options. Joined values are consumed regardless of the option name.
var targetValueOptions = map[string][]string{
	"aws":       strings.Fields("--region --output --query --endpoint-url --ca-bundle --color --cli-read-timeout --cli-connect-timeout --cli-binary-format --cli-input-json --cli-input-yaml --profile-name --output-file --outfile --name --alias --profile-file --generate-cli-skeleton --table-name --bucket --key --queue-url"),
	"gcloud":    strings.Fields("--account --configuration --billing-project --flags-file --impersonate-service-account --format --verbosity --access-token-file --filter --zone --region --limit"),
	"bq":        strings.Fields("--flagfile --location --format --dataset_id --credential_file --impersonate_service_account"),
	"wrangler":  strings.Fields("--config -c --cwd --env-file --name --project-name --branch --command --file --persist-to --ip --port --var --compatibility-date"),
	"az":        strings.Fields("--output -o --query --resource-group -g --name -n --location -l --tenant --username -u --password -p"),
	"kubectl":   strings.Fields("--namespace -n --kubeconfig --server -s --cluster --user --token --certificate-authority --client-certificate --client-key --request-timeout --as --as-group --as-uid --as-user-extra --kuberc --cache-dir -f --filename -o --output -c --container -l --selector -v --v --from-literal --from-file --from-env-file --field-manager --field-selector --chunk-size --sort-by --subresource --timeout --raw --prune-allowlist --template --log-flush-frequency --patch -p --type --image --replicas --grace-period --propagation-policy --kustomize -k --since --since-time --tail --limit-bytes --max-log-requests --pod-running-timeout"),
	"helm":      strings.Fields("--kubeconfig --namespace -n --kube-apiserver --kube-as-user --kube-as-group --kube-ca-file --kube-token --kube-tls-server-name --repository-cache --repository-config --registry-config --values -f --set --set-string --set-file --set-json --set-literal --burst-limit --qps --filter --max -m --offset --output -o --timeout --version --description --post-renderer --post-renderer-args --repo --username --password --kube-context --labels --revision --history-max"),
	"terraform": {"-chdir"},
	"tofu":      {"-chdir"},
	"pulumi":    strings.Fields("--cwd -C --color --profiling --tracing --verbose -v --config -c --config-file --target -t"),
	"firebase":  strings.Fields("--config -c --token --only --except --account"),
	"fly":       strings.Fields("--config -c --access-token -t --org -o --region -r --image -i"),
	"flyctl":    strings.Fields("--config -c --access-token -t --org -o --region -r --image -i"),
	"heroku":    strings.Fields("--remote -r"),
}

// pflag options with NoOptDefVal (including booleans) take values only with "=".
var targetNoOperandOptions = map[string][]string{
	"kubectl": strings.Fields("-h --help --client --insecure-skip-tls-verify --match-server-version --disable-compression --insecure-skip-tls-verify-backend --ignore-not-found --all --all-namespaces -A --watch -w --watch-only --show-labels --show-kind --no-headers --dry-run --cascade --validate --minify --flatten --now --interactive --timestamps --prefix --ignore-errors --all-containers --all-pods --follow --previous --recursive -R --server-side --force-conflicts --wait --force --prune --tty -t --stdin -i --show-managed-fields"),
	"helm":    strings.Fields("-h --help --debug --kube-insecure-skip-tls-verify --all -a --all-namespaces -A --deployed --failed --pending --superseded --uninstalled --uninstalling --date -d --reverse -r --short -q --no-headers --dry-run --create-namespace --atomic --wait --wait-for-jobs --install -i --dependency-update --include-crds --skip-crds --is-upgrade --verify --force --reset-values --reuse-values --insecure-skip-tls-verify --plain-http --hide-secret --no-hooks"),
}

type targetArgAmbiguity struct {
	operation bool
	control   bool // An ambiguous operand may hide a target or display flag.
}

// visit sees only actual options, with their operands removed from the
// positional words. The command after an exec separator is never inspected.
func targetArgs(cmd string, rule *targetRule, args []string, visit func(name, value string, joined bool)) (positional []string, ambiguity targetArgAmbiguity) {
	if rule == nil {
		return nil, ambiguity
	}
	values := targetValueOptions[cmd]
	noOperandOptions, pflag := targetNoOperandOptions[cmd]
	noOperand := func(name string) bool {
		if cmd == "kubectl" {
			switch arg(positional, 0) {
			case "logs":
				if name == "-f" || name == "-p" {
					return true
				}
			case "config":
				if name == "--raw" {
					return true
				}
			}
		}
		return has(noOperandOptions, name)
	}
	takesValue := func(name string) bool {
		return !noOperand(name) && (has(rule.flags, name) || has(rule.short, name) || has(values, name) ||
			cmd == "aws" && awsProfileAbbreviation(name) ||
			cmd == "helm" && arg(positional, 0) == "template" && has([]string{"-s", "--show-only", "--output-dir"}, name))
	}
	for n := 0; n < len(args); n++ {
		word := args[n]
		if word == "--" {
			break
		}
		if !strings.HasPrefix(word, "-") || word == "-" {
			positional = append(positional, word)
			continue
		}
		if pflag && len(word) > 2 && word[1] != '-' {
			// pflag permits boolean shorthands before another flag or a
			// shorthand with an attached operand, such as -itcsidecar.
			shorts := word[1:]
			for len(shorts) > 1 && shorts[1] != '=' && noOperand("-"+shorts[:1]) {
				visit("-"+shorts[:1], "", false)
				shorts = shorts[1:]
			}
			word = "-" + shorts
		}
		name, value, joined := strings.Cut(word, "=")
		if !joined && len(word) > 2 && word[1] != '-' &&
			(has(rule.short, word[:2]) || pflag && takesValue(word[:2])) {
			name, value, joined = word[:2], word[2:], true
		}
		if !joined && n+1 < len(args) && args[n+1] != "--" {
			if takesValue(name) {
				// Before the kubectl operation, an overloaded shorthand
				// may be a boolean (logs) or take a value (delete/patch).
				if cmd == "kubectl" && len(positional) == 0 && (name == "-f" || name == "-p") {
					ambiguity.control = ambiguity.control || targetControlInOptionRun(args[n+1:], rule.flags)
				}
				n++
				value = args[n]
			} else if pflag && !noOperand(name) {
				// An unfamiliar pflag option may consume a following token,
				// including another flag. Keep already identified local
				// operations, but do not trust a potentially hidden target.
				ambiguity.operation = ambiguity.operation || len(positional) == 0
				ambiguity.control = ambiguity.control || targetControlInOptionRun(args[n+1:], rule.flags)
				n++
			}
		}
		visit(name, value, joined)
	}
	return positional, ambiguity
}

func targetControlInOptionRun(args, flags []string) bool {
	for _, word := range args {
		if word == "--" || !strings.HasPrefix(word, "-") {
			break
		}
		name, _, _ := strings.Cut(word, "=")
		if has(flags, name) || name == "--help" || name == "--client" ||
			len(name) > 1 && name[1] != '-' && strings.Contains(name[1:], "h") {
			return true
		}
	}
	return false
}

func awsProfileAbbreviation(name string) bool {
	return len(name) >= 3 && name != "--profile" && strings.HasPrefix("--profile", name)
}

type targetInvocation struct {
	cmd, label          string
	rule                *targetRule
	flags               []string
	short               []string
	example             string
	values              []string
	abbreviatedProfiles []string
	ambiguousTarget     bool
	requires            bool
}

func cloudTarget(i Input) targetInvocation {
	cmd, args := cloudCommand(filepath.Base(i.Command), i.Args)
	rule := targetRuleFor(cmd)
	if rule == nil {
		return targetInvocation{}
	}
	t := targetInvocation{cmd: cmd, rule: rule, flags: rule.flags, short: rule.short, example: rule.example}
	var client, help bool
	var projectNames []string
	pos, ambiguity := targetArgs(cmd, rule, args, func(name, value string, joined bool) {
		if joined && (i.unknownValue(name+"="+value) || i.unknownValue(name+value)) {
			value = unresolvedPlaceholder
		}
		switch name {
		case "--client":
			client = !joined || value == "true"
		case "--help", "-h":
			help = !joined || value == "true"
		case "--project-name":
			projectNames = append(projectNames, value)
		}
		if has(rule.flags, name) || has(rule.short, name) {
			t.values = append(t.values, value)
		} else if cmd == "aws" && awsProfileAbbreviation(name) {
			t.abbreviatedProfiles = append(t.abbreviatedProfiles, value)
		}
	})
	t.requires = ambiguity.operation || rule.requires(pos)
	t.ambiguousTarget = ambiguity.control
	switch cmd {
	case "aws":
		t.requires = t.requires && !(len(args) == 1 && args[0] == "--version")
	case "bq", "az", "firebase":
		t.requires = t.requires && !(len(args) == 1 && has([]string{"--version", "--help", "-h"}, args[0]))
	case "gcloud":
		t.requires = t.requires && !help && !(len(args) == 1 && args[0] == "--version")
	case "fly", "flyctl", "heroku":
		t.requires = t.requires && !(len(args) == 1 && help)
	case "kubectl":
		t.requires = t.requires && (ambiguity.operation || ambiguity.control || !help && !(arg(pos, 0) == "version" && client))
	case "helm":
		t.requires = t.requires && (ambiguity.operation || ambiguity.control || !help)
	case "wrangler":
		w := wranglerTarget(args)
		if len(args) == 1 && wranglerInfoFlags[args[0]] || w.d1 && (w.local || w.help) {
			t.requires = false
		}
		if arg(pos, 0) == "pages" {
			t.flags, t.short, t.values = []string{"--project-name"}, nil, projectNames
			t.example = "wrangler pages deploy ./dist --project-name my-pages"
		}
	}
	if len(rule.envAssign) > 0 {
		key := rule.envAssign[0]
		t.label = key + "=<名前>"
		t.example = strings.Replace(t.example, " terraform ", " "+cmd+" ", 1)
		t.values = i.workspaceAssignments
		// A bare exec or shim receives argv and the final environment only.
		// The parsed shell line, when available, is where provenance is enforced.
		if !i.targetAssignmentsKnown && len(t.values) == 0 && i.Env[key] != "" {
			t.requires = false
		}
	} else {
		t.label = t.flags[0] + " <名前>"
	}
	return t
}

func targetRequired(i Input) (Verdict, bool) {
	t := cloudTarget(i)
	if t.rule == nil || !t.requires {
		return Verdict{}, false
	}
	valid := t.cmd == "aws" && len(t.values) == 0 && awsLoopback(i)
	if len(t.values) > 0 && !t.ambiguousTarget {
		valid = true
		first := ""
		for _, values := range [][]string{t.values, t.abbreviatedProfiles} {
			for _, value := range values {
				if strings.TrimSpace(value) == "" || strings.HasPrefix(value, "-") {
					valid = false
					continue
				}
				if i.unknownValue(value) {
					continue
				}
				if first != "" && value != first {
					valid = false
				}
				first = value
			}
		}
	}
	if valid {
		return Verdict{}, false
	}
	reason := t.cmd + " には操作する環境の指定（" + t.label + "）を付けてください。既定の環境を使うときも名前を書きます（例: " +
		t.example + "）。指定の無い " + t.cmd + " は、承認を出さずに止めます。"
	return result("deny", "target-required", reason), true
}

type wranglerOperation struct {
	command   string
	sql       []string
	d1, local bool
	help      bool
}

func wranglerTarget(args []string) wranglerOperation {
	var w wranglerOperation
	var local, remote, help bool
	pos, _ := targetArgs("wrangler", targetRuleFor("wrangler"), args, func(name, value string, joined bool) {
		switch name {
		case "--local":
			local = !joined || value == "true"
		case "--remote":
			remote = true
		case "--help", "-h":
			help = !joined || value == "true"
		case "--command":
			w.sql = append(w.sql, value)
		}
	})
	w.command = arg(pos, 0)
	w.d1 = operation(pos, "d1", "execute")
	w.local = local && !remote
	w.help = help && (len(pos) == 2 || len(pos) == 3)
	return w
}

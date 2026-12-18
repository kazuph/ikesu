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

// Wrangler can be the executable selected by a package runner. Runner options
// end at that executable, so its values cannot satisfy Wrangler's requirement.
func wranglerInvocation(cmd string, args []string) ([]string, bool) {
	switch cmd {
	case "npx", "bunx", "pnpx", "pnpm", "bun", "npm":
		for len(args) > 0 && strings.HasPrefix(args[0], "-") && args[0] != "--" {
			name, _, joined := strings.Cut(args[0], "=")
			args = args[1:]
			if !joined && has(strings.Fields("-p --package --prefix --registry -C --dir --cwd"), name) {
				args = args[min(1, len(args)):]
			}
		}
		if cmd == "pnpm" || cmd == "npm" || cmd == "bun" {
			if arg(args, 0) != "exec" && !(cmd == "bun" && arg(args, 0) == "x") {
				return nil, false
			}
			args = args[1:]
		}
		if arg(args, 0) == "--" {
			args = args[1:]
		}
		cmd = filepath.Base(arg(args, 0))
		if len(args) > 0 {
			args = args[1:]
		}
	}
	name, _, _ := strings.Cut(cmd, "@")
	return args, name == "wrangler"
}

// Value options that can precede an operation or whose operands can look like
// target options. Joined values are consumed regardless of the option name.
var targetValueOptions = map[string][]string{
	"aws":       strings.Fields("--region --output --query --endpoint-url --ca-bundle --color --cli-read-timeout --cli-connect-timeout --cli-binary-format --cli-input-json --cli-input-yaml --generate-cli-skeleton --table-name --bucket --key --queue-url"),
	"gcloud":    strings.Fields("--account --configuration --billing-project --flags-file --impersonate-service-account --format --verbosity --access-token-file --filter --zone --region --limit"),
	"bq":        strings.Fields("--flagfile --location --format --dataset_id --credential_file --impersonate_service_account"),
	"wrangler":  strings.Fields("--config -c --cwd --env-file --name --project-name --branch --command --file --persist-to --ip --port --var --compatibility-date"),
	"az":        strings.Fields("--output -o --query --resource-group -g --name -n --location -l --tenant --username -u --password -p"),
	"kubectl":   strings.Fields("--namespace -n --kubeconfig --server -s --cluster --user --token --certificate-authority --client-certificate --client-key --request-timeout --as --as-group --as-uid --cache-dir -f --filename -o --output -c --container -l --selector -v --v"),
	"helm":      strings.Fields("--kubeconfig --namespace -n --kube-apiserver --kube-as-user --kube-as-group --kube-ca-file --kube-token --kube-tls-server-name --repository-cache --repository-config --registry-config --values -f --set --set-string --set-file --set-json"),
	"terraform": {"-chdir"},
	"tofu":      {"-chdir"},
	"pulumi":    strings.Fields("--cwd -C --color --profiling --tracing --verbose -v --config -c --config-file --target -t"),
	"firebase":  strings.Fields("--config -c --token --only --except --account"),
	"fly":       strings.Fields("--config -c --access-token -t --org -o --region -r --image -i"),
	"flyctl":    strings.Fields("--config -c --access-token -t --org -o --region -r --image -i"),
	"heroku":    strings.Fields("--remote -r"),
}

// visit sees only actual options, with their operands removed from the
// positional words. The command after an exec separator is never inspected.
func targetArgs(cmd string, rule *targetRule, args []string, visit func(name, value string, joined bool)) []string {
	if rule == nil {
		return nil
	}
	var positional []string
	for n := 0; n < len(args); n++ {
		word := args[n]
		if word == "--" {
			break
		}
		if !strings.HasPrefix(word, "-") || word == "-" {
			positional = append(positional, word)
			continue
		}
		name, value, joined := strings.Cut(word, "=")
		if !joined {
			for _, short := range rule.short {
				if tail, ok := strings.CutPrefix(word, short); ok && tail != "" {
					name, value, joined = short, tail, true
					break
				}
			}
		}
		if !joined && (has(rule.flags, name) || has(rule.short, name) || has(targetValueOptions[cmd], name)) {
			if n+1 < len(args) && args[n+1] != "--" {
				n++
				value = args[n]
			}
		}
		visit(name, value, joined)
	}
	return positional
}

type targetInvocation struct {
	cmd, label string
	rule       *targetRule
	flags      []string
	short      []string
	example    string
	values     []string
	requires   bool
}

func cloudTarget(i Input) targetInvocation {
	cmd, args := filepath.Base(i.Command), i.Args
	if inner, ok := wranglerInvocation(cmd, args); ok {
		cmd, args = "wrangler", inner
	}
	rule := targetRuleFor(cmd)
	if rule == nil {
		return targetInvocation{}
	}
	t := targetInvocation{cmd: cmd, rule: rule, flags: rule.flags, short: rule.short, example: rule.example}
	var client bool
	var projectNames []string
	pos := targetArgs(cmd, rule, args, func(name, value string, joined bool) {
		switch name {
		case "--client":
			client = !joined || value == "true"
		case "--project-name":
			projectNames = append(projectNames, value)
		}
		if has(rule.flags, name) || has(rule.short, name) {
			t.values = append(t.values, value)
		}
	})
	t.requires = rule.requires(pos)
	switch cmd {
	case "aws":
		t.requires = t.requires && !(len(args) == 1 && args[0] == "--version")
	case "gcloud", "bq", "az", "firebase":
		t.requires = t.requires && !(len(args) == 1 && has([]string{"--version", "--help", "-h"}, args[0]))
	case "kubectl":
		t.requires = t.requires && !(arg(pos, 0) == "version" && client)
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
	if len(t.values) > 0 {
		valid = true
		first := t.values[0]
		for _, value := range t.values {
			if strings.TrimSpace(value) == "" || strings.HasPrefix(value, "-") ||
				value != first && !i.unknownValue(value) && !i.unknownValue(first) {
				valid = false
			}
			if i.unknownValue(first) {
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
	pos := targetArgs("wrangler", targetRuleFor("wrangler"), args, func(name, value string, joined bool) {
		switch name {
		case "--local":
			local = !joined || value == "true"
		case "--remote":
			remote = true
		case "--help":
			help = !joined || value == "true"
		case "--command":
			w.sql = append(w.sql, value)
		}
	})
	w.command = arg(pos, 0)
	w.d1 = operation(pos, "d1", "execute")
	w.local = local && !remote
	w.help = help && len(pos) == 2
	return w
}

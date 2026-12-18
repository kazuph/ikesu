package cli

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/kazuph/ikesu/internal/config"
)

const configUsage = "usage: ikesu config check | ikesu config notify --json | ikesu config keys --json | ikesu config migrate [--write] [--preserve-v1]"

func (r *runner) configCLI(args []string) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(r.out(), configUsage)
		return 0
	}
	if len(args) > 0 && args[0] == "migrate" {
		return r.configMigrate(args[1:])
	}
	if len(args) == 2 && args[0] == "notify" && args[1] == "--json" {
		return r.configNotify()
	}
	if len(args) == 2 && args[0] == "keys" && args[1] == "--json" {
		return r.configKeys()
	}
	if len(args) != 1 || args[0] != "check" {
		return usageErr(r, configUsage)
	}
	c, err := config.Load()
	fmt.Fprintf(r.out(), "config_version: v%d\n", c.EffectiveConfigVersion())
	if err == nil && len(c.Warnings) == 0 {
		fmt.Fprintln(r.out(), "config: ok")
		return 0
	}
	fmt.Fprintln(r.out(), "config: issues found")
	if err != nil {
		fmt.Fprintf(r.out(), "config parse error: %v; using defaults\n", err)
	}
	for _, warning := range c.Warnings {
		fmt.Fprintln(r.out(), warning)
	}
	return 1
}

func (r *runner) configMigrate(args []string) int {
	write, preserveV1 := false, false
	for _, arg := range args {
		switch arg {
		case "--write":
			write = true
		case "--preserve-v1":
			preserveV1 = true
		case "--help", "-h":
			fmt.Fprintln(r.out(), configUsage)
			return 0
		default:
			return usageErr(r, configUsage)
		}
	}

	var plan config.MigratePlan
	var err error
	if write {
		plan, err = config.ApplyMigrate(config.Path(), preserveV1)
	} else {
		plan, err = config.PlanMigrateOptions(config.Path(), preserveV1)
	}
	if err != nil {
		fmt.Fprintln(r.errOut(), err)
		return 1
	}
	if plan.AlreadyCurrent {
		fmt.Fprintf(r.out(), "%s: already uses v%d defaults\n", plan.Path, plan.TargetVersion)
		return 0
	}
	fmt.Fprintf(r.out(), "--- %s (v%d)\n+++ %s (v%d)\n", plan.Path, plan.CurrentVersion, plan.Path, plan.TargetVersion)
	fmt.Fprintf(r.out(), "+ config_version = %d\n", plan.TargetVersion)
	for _, change := range plan.Changes {
		if preserveV1 {
			fmt.Fprintf(r.out(), "+ %s = %s (preserves v1 default)\n", change.Key, change.V1Value)
			continue
		}
		fmt.Fprintf(r.out(), "- %s = %s\n+ %s = %s\n", change.Key, change.V1Value, change.Key, change.V2Value)
	}
	if !write {
		fmt.Fprintln(r.out(), "Dry run. Use --write to save, or --write --preserve-v1 to keep v1 behavior.")
	}
	return 0
}

// configNotify は config.toml の [notify] を JSON で出す（Slack のプラグインが読む）。
func (r *runner) configNotify() int {
	c, err := config.Load()
	if err != nil {
		fmt.Fprintf(r.errOut(), "config parse error: %v\n", err)
		return 1
	}
	raw, err := json.Marshal(c.NotifyJSON())
	if err != nil {
		fmt.Fprintln(r.errOut(), err)
		return 1
	}
	fmt.Fprintln(r.out(), string(raw))
	return 0
}

type configKeysAction struct {
	Action string   `json:"action"`
	Keys   []string `json:"keys"`
}

type configKeysCommand struct {
	Key         string `json:"key"`
	Type        string `json:"type"`
	Description string `json:"description"`
	Command     string `json:"command"`
}

type configKeysOutput struct {
	Prefix   string              `json:"prefix"`
	Actions  []configKeysAction  `json:"actions"`
	Commands []configKeysCommand `json:"commands"`
	Error    string              `json:"error,omitempty"`
}

// configKeys は、実際に効いているキーの割り当てを JSON で出す（Ikesu.app が
// ⌘ を長押ししたときの早見表に使う）。設定が読めないときは、画面と同じく
// 既定の割り当てを出し、error に理由を書く。
func (r *runner) configKeys() int {
	c, err := config.Load()
	out := configKeysOutput{Prefix: c.Keys.Prefix, Actions: []configKeysAction{}, Commands: []configKeysCommand{}}
	if out.Prefix == "" {
		out.Prefix = "ctrl+b"
	}
	if err != nil {
		out.Error = err.Error()
	}
	names := make([]string, 0, len(config.ActionDefaults))
	for name := range config.ActionDefaults {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		bindings := c.ActionBindings(name)
		if name == "workspace_search" {
			bindings = c.WorkspaceSearchBindings()
		}
		keys := []string{}
		for _, spec := range bindings {
			if spec != "" {
				keys = append(keys, spec)
			}
		}
		if len(keys) > 0 {
			out.Actions = append(out.Actions, configKeysAction{Action: name, Keys: keys})
		}
	}
	for _, binding := range c.Keys.Command {
		if binding.Key == "" {
			continue
		}
		out.Commands = append(out.Commands, configKeysCommand{Key: binding.Key, Type: binding.Type, Description: binding.Description, Command: binding.Command})
	}
	raw, err := json.Marshal(out)
	if err != nil {
		fmt.Fprintln(r.errOut(), err)
		return 1
	}
	fmt.Fprintln(r.out(), string(raw))
	return 0
}

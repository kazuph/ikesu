package session

import (
	"github.com/kazuph/ikesu/internal/detect"
	"github.com/kazuph/ikesu/internal/platform"
	"strings"
)

type NativeResumeSpec struct {
	Flag, Source string
	// ReportOnly means the launch flag also takes a shortened id, so it is no
	// evidence of the exact conversation. Only the agent's own report is.
	ReportOnly bool
}

var NativeResumeAgents = map[string]NativeResumeSpec{
	"grok":  {Flag: "--resume", Source: "ikesu:grok"},
	"qwen":  {Flag: "--resume", Source: "ikesu:qwen"},
	"agy":   {Flag: "--conversation", Source: "ikesu:antigravity_cli"},
	"letta": {Flag: "--conversation", Source: "ikesu:letta"},
	"pi":    {Flag: "--session", Source: "ikesu:pi", ReportOnly: true},
}

// Only the documented native launch flag is session evidence for these agents.
func ObserveNativeResume(pr platform.ForegroundProcess) (id string, native, ok bool) {
	args := pr.Argv
	argv0 := ""
	if len(args) > 0 {
		argv0 = args[0]
	}
	agent := detect.Identify(pr.Name, argv0)
	spec, native := NativeResumeAgents[agent]
	if !native {
		return "", false, false
	}
	if spec.ReportOnly {
		return "", true, true
	}
	for i, arg := range args {
		value := ""
		if arg == spec.Flag {
			if i+1 >= len(args) {
				return "", true, false
			}
			value = args[i+1]
		} else if strings.HasPrefix(arg, spec.Flag+"=") {
			value = strings.TrimPrefix(arg, spec.Flag+"=")
		} else {
			continue
		}
		if !SafeSessionID(value) || id != "" && id != value {
			return "", true, false
		}
		id = value
	}
	return id, true, true
}

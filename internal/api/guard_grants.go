package api

import "time"

const (
	MethodGuardGrants   = "guard.grants"
	GuardGrantsFilename = "guard-space-grants.json"
	GuardSpace1h        = "space_1h"
	GuardSpace3h        = "space_3h"
	GuardSpace6h        = "space_6h"
	GuardSpace12h       = "space_12h"
	GuardSpace24h       = "space_24h"
	// GuardSpaceGroup is the DecisionOption.Group shared by the space-grant
	// durations: answering UIs show them as one 任せる button with an hours
	// pulldown.
	GuardSpaceGroup = "space"
)

// GuardSpaceOptions lists the space-grant option IDs in the order the guard
// offers them. The first is the default choice of the hours pulldown.
// space_12h and space_24h keep their IDs so answers from older UIs still work.
var GuardSpaceOptions = []string{GuardSpace1h, GuardSpace3h, GuardSpace6h, GuardSpace12h, GuardSpace24h}

func GuardSpaceDuration(option string) time.Duration {
	switch option {
	case GuardSpace1h:
		return time.Hour
	case GuardSpace3h:
		return 3 * time.Hour
	case GuardSpace6h:
		return 6 * time.Hour
	case GuardSpace12h:
		return 12 * time.Hour
	case GuardSpace24h:
		return 24 * time.Hour
	}
	return 0
}

// GuardGrantClass validates a space-grant class/rule identifier shared by the
// guard and its server. Self-protection rules ("guard-boundary") are never
// eligible for space grants.
func GuardGrantClass(class string) bool {
	if len(class) == 0 || len(class) > 64 || class == "guard-boundary" {
		return false
	}
	for i := 0; i < len(class); i++ {
		c := class[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

type GuardSpaceGrant struct {
	Class   string    `json:"class"`
	Expires time.Time `json:"expires"`
}

type GuardGrantInfo struct {
	GuardSpaceGrant
	WorkspaceID    string `json:"workspace_id"`
	WorkspaceLabel string `json:"workspace_label,omitempty"`
}

type GuardGrantsParams struct {
	Workspace string `json:"workspace,omitempty"`
	Class     string `json:"class,omitempty"`
	RevokeAll bool   `json:"revoke_all,omitempty"`
}

type GuardGrantsResult struct {
	Grants  []GuardGrantInfo `json:"grants"`
	Revoked int              `json:"revoked,omitempty"`
}

// GuardSpaceDecision is written by the server after authenticating the guard entry.
type GuardSpaceDecision struct {
	WorkspaceID         string   `json:"workspace_id"`
	WorkspaceGeneration string   `json:"workspace_generation"`
	Classes             []string `json:"classes"`
	Owner               int      `json:"owner"`
	ProcessStart        string   `json:"process_start"`
	Revoked             bool     `json:"revoked,omitempty"`
}

func (d Decision) IsApproval() bool {
	if d.Status != "answered" || d.Answer == nil || d.Answer.OptionID == nil {
		return false
	}
	for _, option := range d.Options {
		if option.ID == *d.Answer.OptionID {
			return option.Role == "approve"
		}
	}
	return false
}

const (
	MethodGuardBridgeStatus = "guard.bridge-status"
	MethodGuardBridgeEnsure = "guard.bridge-ensure"
)

type GuardBridgeStatusParams struct {
	PID int `json:"pid"`
}
type GuardBridgeStatusResult struct {
	Registered bool `json:"registered"`
}
type GuardBridgeEnsureParams struct {
	PluginID  string `json:"plugin_id"`
	CheckOnly bool   `json:"check_only,omitempty"`
}

package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

func (r *runner) guardGrants(args []string) int {
	var params api.GuardGrantsParams
	switch {
	case len(args) == 0:
	case len(args) == 1 && args[0] == "--revoke-all":
		params.RevokeAll = true
	case (len(args) == 2 || len(args) == 3) && args[0] == "--revoke" && args[1] != "" && !strings.HasPrefix(args[1], "--"):
		params.Workspace = args[1]
		if len(args) == 3 {
			params.Class = args[2]
			if !api.GuardGrantClass(params.Class) {
				return usageErr(r, "unknown guard grant class")
			}
		}
	default:
		return usageErr(r, "guard grants [--revoke <space> [class] | --revoke-all]")
	}
	data, err := r.request("cli:guard:grants", api.MethodGuardGrants, params)
	var response api.Response
	var result api.GuardGrantsResult
	if err == nil {
		err = json.Unmarshal(data, &response)
	}
	if err == nil && response.Err != nil {
		err = response.Err
	}
	if err == nil {
		err = json.Unmarshal(response.Result, &result)
	}
	if err != nil {
		fmt.Fprintln(r.errOut(), err)
		return 1
	}
	if params.RevokeAll || params.Workspace != "" {
		fmt.Fprintf(r.out(), "取り消した許可 %d 件\n", result.Revoked)
		return 0
	}
	if len(result.Grants) == 0 {
		fmt.Fprintln(r.out(), "有効なスペース許可はありません")
		return 0
	}
	now := time.Now()
	for _, grant := range result.Grants {
		remaining := max(grant.Expires.Sub(now), 0).Round(time.Second)
		fmt.Fprintf(r.out(), "%s\t%s\t%s\t%s\n", grant.WorkspaceID, grant.WorkspaceLabel, grant.Class, remaining)
	}
	return 0
}

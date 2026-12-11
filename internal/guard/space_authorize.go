package guard

import (
	"slices"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

type spaceAsk struct {
	tier  int
	class string
	key   grantKey
	input Input
}

func makeSpaceAsk(i Input, v Verdict, key grantKey) spaceAsk {
	// Input itself can point at the line verdict through the judgement.
	i.judgement = nil
	return spaceAsk{tier: v.effectiveTier(), class: v.GrantClass, key: key, input: i}
}

func spaceAsks(i Input, v Verdict) []spaceAsk {
	if v.spaceAsks != nil {
		return v.spaceAsks
	}
	return []spaceAsk{makeSpaceAsk(i, v, grantKey{v.TempKey, v.DayKey})}
}

func spaceClasses(i Input, v Verdict, m Marker) []string {
	identity := i.SpaceIdentity
	if v.Tier != TierL3 || m.OutsidePane || identity == nil || !identity.Match ||
		identity.WorkspaceID == "" || identity.WorkspaceGeneration == "" {
		return nil
	}
	var classes []string
	for _, ask := range spaceAsks(i, v) {
		if ask.tier != TierL3 {
			continue
		}
		if !api.GuardGrantClass(ask.class) {
			return nil
		}
		if !slices.Contains(classes, ask.class) {
			classes = append(classes, ask.class)
		}
	}
	slices.Sort(classes)
	return classes
}

func matchSpaceGrants(root string, i Input, v Verdict, classes []string, now time.Time) []api.GuardSpaceGrant {
	if len(classes) == 0 {
		return nil
	}
	grants := make([]api.GuardSpaceGrant, 0, len(classes))
	for _, class := range classes {
		index := slices.IndexFunc(i.SpaceIdentity.SpaceGrants, func(g api.GuardSpaceGrant) bool {
			return g.Class == class && g.Expires.After(now)
		})
		if index == -1 {
			return nil
		}
		grants = append(grants, i.SpaceIdentity.SpaceGrants[index])
	}
	for _, ask := range spaceAsks(i, v) {
		if ask.tier == TierL2 {
			individual := Verdict{Decision: "ask", Tier: TierL2, TempKey: ask.key.Temp, DayKey: ask.key.Day}
			if applyGrants(root, individual, now).Decision != "allow" {
				return nil
			}
		}
	}
	return grants
}

func spaceGrantImpact(i Input, v Verdict) (commandImpact, bool) {
	var impact commandImpact
	for _, ask := range spaceAsks(i, v) {
		if ask.class != "rm" && ask.class != "mv" {
			continue
		}
		input := ask.input
		args, ok := destructiveSpaceArgs(input, ask.class)
		if !ok {
			return commandImpact{}, false
		}
		input.Args = args
		current := impactOf(input)
		impact.lines = append(impact.lines, current.lines...)
		impact.targets = append(impact.targets, current.targets...)
	}
	return impact, true
}

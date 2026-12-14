package guard

import (
	"slices"
	"time"

	"github.com/kazuph/ikesu/internal/api"
)

type spaceAsk struct {
	tier  int
	rule  string
	class string
	key   grantKey
	input Input
}

func makeSpaceAsk(i Input, v Verdict, key grantKey) spaceAsk {
	// Input itself can point at the line verdict through the judgement.
	i.judgement = nil
	return spaceAsk{tier: v.effectiveTier(), rule: v.Rule, class: v.GrantClass, key: key, input: i}
}

func spaceAsks(i Input, v Verdict) []spaceAsk {
	if v.spaceAsks != nil {
		return v.spaceAsks
	}
	return []spaceAsk{makeSpaceAsk(i, v, grantKey{v.TempKey, v.DayKey})}
}

// spaceClasses は、確認でスペース許可を出せる class。L3 の行（L3 の ask を1つでも含む行）には
// 出さない（L3 は毎回聞く。2026-12-14 店長の決定）。
func spaceClasses(i Input, v Verdict, m Marker) []string {
	identity := i.SpaceIdentity
	if m.OutsidePane || identity == nil || !identity.Match ||
		identity.WorkspaceID == "" || identity.WorkspaceGeneration == "" || !offersGrants(v.Tier) {
		return nil
	}
	var classes []string
	for _, ask := range spaceAsks(i, v) {
		if ask.tier == TierL1 {
			continue
		}
		if ask.tier == TierL3 {
			return nil
		}
		class := ask.class
		if class == "" {
			class = ask.rule
		}
		if !api.GuardGrantClass(class) {
			return nil
		}
		if !slices.Contains(classes, class) {
			classes = append(classes, class)
		}
	}
	slices.Sort(classes)
	return classes
}

// matchSpaceGrants は、行の ask を全部覆うスペース許可。L3 の行・L3 の ask は、許可があっても
// 覆わない（L3 は毎回聞く。この変更の前に記録した許可も L3 には効かせない）。
func matchSpaceGrants(root string, i Input, v Verdict, classes []string, now time.Time) []api.GuardSpaceGrant {
	if len(classes) == 0 || !offersGrants(v.Tier) {
		return nil
	}
	var grants []api.GuardSpaceGrant
	seen := map[string]bool{}
	for _, ask := range spaceAsks(i, v) {
		if ask.tier == TierL1 {
			continue
		}
		if ask.tier == TierL3 {
			return nil
		}
		class := ask.class
		if class == "" {
			class = ask.rule
		}
		index := slices.IndexFunc(i.SpaceIdentity.SpaceGrants, func(g api.GuardSpaceGrant) bool {
			return g.Class == class && g.Expires.After(now)
		})
		if index != -1 {
			if !seen[class] {
				seen[class] = true
				grants = append(grants, i.SpaceIdentity.SpaceGrants[index])
			}
			continue
		}
		if ask.tier == TierL2 {
			individual := Verdict{Decision: "ask", Tier: TierL2, TempKey: ask.key.Temp, DayKey: ask.key.Day}
			if applyGrants(root, individual, now).Decision == "allow" {
				continue
			}
		}
		return nil
	}
	if len(grants) == 0 {
		return nil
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

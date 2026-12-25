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
	rule := v.Rule
	if v.effectiveTier() == TierL3 {
		rule = v.tierRuleName() // what makes it dangerous, not what was asked first
	}
	return spaceAsk{tier: v.effectiveTier(), rule: rule, class: v.GrantClass, key: key, input: i}
}

func spaceAsks(i Input, v Verdict) []spaceAsk {
	if v.spaceAsks != nil {
		return v.spaceAsks
	}
	return []spaceAsk{makeSpaceAsk(i, v, grantKey{v.TempKey, v.DayKey})}
}

// spaceNeed は、行を任せるのに要る許可の1つ。ask が nil なら、行全体のティアの分。
type spaceNeed struct {
	class string
	ask   *spaceAsk
}

// spaceNeeds は、行の ask を全部任せるのに要る許可。L1 は聞かないので要らない。L3 の ask は、
// 規則ごとの短い許可（最長30分）の class にして、L2 までの長い許可では通さない。
func spaceNeeds(i Input, v Verdict) []spaceNeed {
	var needs []spaceNeed
	danger := false
	asks := spaceAsks(i, v)
	for k := range asks {
		ask := &asks[k]
		switch ask.tier {
		case TierL1:
			continue
		case TierL2:
			class := ask.class
			if class == "" {
				class = ask.rule
			}
			if !api.GuardGrantClass(class) {
				class = "l2." + class
			}
			needs = append(needs, spaceNeed{class, ask})
		default:
			danger = true
			rule := ask.rule
			if rule == "guard-boundary" && ask.class != "" {
				// Running a program through another (find -exec, xargs) must not
				// also delegate changes to the guard itself.
				rule = ask.class
			}
			needs = append(needs, spaceNeed{api.GuardShortClass(rule), ask})
		}
	}
	// 行のティアだけが L3 のとき（個々の ask では言い表せない理由）も、短い許可を求める。
	if !danger && v.effectiveTier() == TierL3 {
		needs = append(needs, spaceNeed{api.GuardShortClass(v.tierRuleName()), nil})
	}
	return needs
}

// spaceClasses は、確認で出すスペース許可（任せる）の class。どの確認にも出す（2026-12-25
// 店長の決定）。スペースを確かめられないとき（ペインの外など）だけは、任せる先が無いので出せない。
func spaceClasses(i Input, v Verdict, m Marker) []string {
	identity := i.SpaceIdentity
	if m.OutsidePane || identity == nil || !identity.Match ||
		identity.WorkspaceID == "" || identity.WorkspaceGeneration == "" {
		return nil
	}
	var classes []string
	for _, need := range spaceNeeds(i, v) {
		if !api.GuardGrantClass(need.class) {
			return nil
		}
		if !slices.Contains(classes, need.class) {
			classes = append(classes, need.class)
		}
	}
	slices.Sort(classes)
	return classes
}

// matchSpaceGrants は、行の ask を全部覆うスペース許可。L3 の ask を覆うのは、L3 用の class の
// 許可（最長30分）だけで、L2 までの許可や、以前に記録した許可は覆わない。
func matchSpaceGrants(root string, i Input, v Verdict, classes []string, now time.Time) []api.GuardSpaceGrant {
	if len(classes) == 0 {
		return nil
	}
	var grants []api.GuardSpaceGrant
	seen := map[string]bool{}
	for _, need := range spaceNeeds(i, v) {
		class, ask := need.class, need.ask
		index := slices.IndexFunc(i.SpaceIdentity.SpaceGrants, func(g api.GuardSpaceGrant) bool {
			return g.Class == class && g.Expires.After(now) && api.GuardSpaceDurationAllowed([]string{class}, g.Expires.Sub(now))
		})
		if index != -1 {
			if !seen[class] {
				seen[class] = true
				grants = append(grants, i.SpaceIdentity.SpaceGrants[index])
			}
			continue
		}
		if ask != nil && ask.tier == TierL2 {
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
		if ask.tier == TierL3 || ask.class != "rm" && ask.class != "mv" {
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

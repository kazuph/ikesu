package guard

import "github.com/kazuph/ikesu/internal/api"

// decide は、1回の確認（authorize）の判定の芯を、IO の無い純関数にしたもの（2026-12-14）。
//
// authorize は、印・規則・許可・記録・判断待ちの返事などの IO をして、その結果を decideInput に
// 入れて decide を呼ぶ。decide はまだ分からない事実が要るときは Need を返し、authorize はその事実
// だけを調べて入れ直してから、もう一度呼ぶ（要らない問い合わせはしない。前の authorize と同じ順・
// 同じ条件で IO をする）。Need が無い結果は、通すか止めるかの最終の答え。
//
// 同じ入力には必ず同じ答えを返すので、入力の全組み合わせを試験で流せる
// （decide_exhaustive_test.go）。
func decide(in decideInput) decideResult {
	r := decideResult{Decision: in.Decision, AllowedBy: in.AllowedBy, Suppressed: in.Suppressed}
	stop := func(why, outcome string) decideResult {
		r.Stop, r.Outcome = why, outcome
		return r
	}
	allow := func(outcome string) decideResult {
		r.Allow, r.Outcome = true, outcome
		return r
	}
	need := func(n decideNeed) decideResult {
		r.Need = n
		return r
	}
	// 1. 印・方針。
	if in.MarkerErr {
		return stop(stopMarker, OutcomeBlocked)
	}
	if !in.Active || !in.PolicyActive {
		r.Inactive = true
		return allow("")
	}
	if !in.Evaluated {
		return need(needVerdict)
	}
	// 決められない ask は L3。
	r.Tier = in.Tier
	if r.Decision == "ask" && (r.Tier < TierL1 || r.Tier > TierL3) {
		r.Tier = TierL3
	}
	// 2. 外側のコマンドの承認（claim・行の承認）。
	if r.Decision == "ask" {
		if in.Outer == factUnknown {
			return need(needOuter)
		}
		if in.Outer == factYes {
			r.Decision, r.Suppressed, r.AllowedBy = "allow", "outer-command", "outer-command"
		}
	}
	// 3. ペインの中の L1 は最初から任せる。
	l1Default := false
	if r.Decision == "ask" && r.Tier == TierL1 && !in.OutsidePane && !in.Record {
		r.Decision, r.AllowedBy = "allow", "l1-default"
		l1Default = true
	}
	// 4. スペース許可（任せる）。L3 にも効く（2026-12-25 店長の決定）。L3 を覆えるのは L3 用の
	// 短い許可だけで、それは matchSpaceGrants が確かめる。
	if r.Decision == "ask" && !in.Record {
		if in.Space == factUnknown {
			return need(needSpace)
		}
		if in.Space == factYes {
			r.Decision, r.Suppressed, r.AllowedBy = "allow", "space-grant", "space-grant"
			if in.SpaceImpact == factUnknown {
				return need(needSpaceImpact)
			}
			if in.SpaceImpact == factNo {
				return stop(stopSpaceImpact, "")
			}
			if in.Logged == factUnknown {
				return need(needLog)
			}
			if in.Logged == factNo {
				return stop(stopLog, "")
			}
			if in.SpaceRecorded == factUnknown {
				r.Outcome = OutcomeSpaceGrantAllow
				return need(needSpaceRecord)
			}
			if in.SpaceRecorded == factNo {
				return stop(stopRecord, OutcomeSpaceGrantAllow)
			}
			return allow(OutcomeSpaceGrantAllow)
		}
	}
	// 5. 一時許可・1日許可。L3 には効かせない。
	if r.Decision == "ask" && r.Tier != TierL3 {
		switch in.Grant {
		case grantUnknown:
			return need(needGrant)
		case grantTemporary, grantDay:
			by := string(in.Grant)
			r.Decision, r.Suppressed, r.AllowedBy = "allow", by, by
		case grantNone:
		}
	}
	// 6. L1 の既定 allow を記録して通す。
	if l1Default {
		if in.RuntimeLine {
			if in.L1Seen == factUnknown {
				return need(needL1Seen)
			}
			if in.L1Seen == factYes {
				return allow("")
			}
		}
		if in.Logged == factUnknown {
			return need(needLog)
		}
		if in.Logged == factNo {
			return stop(stopLog, "")
		}
		return allow(OutcomeL1Allow)
	}
	// 7. 記録。record では記録できなくても止めない。
	if in.Logged == factUnknown {
		return need(needLog)
	}
	if in.Logged == factNo && !in.Record {
		return stop(stopLog, "")
	}
	if in.Record || r.Decision == "allow" {
		r.Recorded = in.Record
		return allow("")
	}
	if r.Decision == "block" {
		return stop(stopBlock, OutcomeBlocked)
	}
	if r.Decision == "deny" {
		return stop(stopDeny, OutcomeDenied)
	}
	// 8. 人に聞く。申請文・サーバー・待ち時間・影響が揃っていなければ止める。
	if !in.ReasonValid {
		return stop(stopNoReason, OutcomeNoReason)
	}
	if !in.AwaitAvailable {
		return stop(stopNoServer, OutcomeNoServer)
	}
	if !in.TimeoutPositive {
		return stop(stopBadTimeout, OutcomeNoServer)
	}
	if in.Counted == factUnknown {
		return need(needCount)
	}
	if in.Counted == factNo {
		return stop(stopSpaceImpact, "")
	}
	r.Options = decideOptions(r.Tier, in.Classes)
	a := in.Answer
	if a == nil {
		return need(needAnswer)
	}
	switch {
	case a.AwaitErr && a.Created:
		return stop(stopAwait, OutcomeWaitFailed)
	case a.AwaitErr:
		return stop(stopAwait, OutcomeNoServer)
	case a.Status == "expired":
		return stop(stopExpired, OutcomeExpired)
	case a.Status == "cancelled":
		return stop(stopCancelled, OutcomeCancelled)
	case a.Status != "answered":
		return stop(stopNotAnswered, OutcomeCancelled)
	case a.Empty:
		return stop(stopEmpty, OutcomeCancelled)
	}
	// 9. 承認のあとで対象が変わったら、承認を無効にして止める。
	if a.Approval {
		if in.Changed == factUnknown {
			return need(needChanged)
		}
		if in.Changed == factYes {
			return stop(stopChanged, OutcomeChangedAfterApproval)
		}
	}
	switch {
	case !a.Approval:
		return stop(stopReject, OutcomeReject)
	case a.Choice == "day_allow":
		r.Outcome = OutcomeDayAllow
	case api.GuardSpaceDuration(a.Choice) == 0:
		r.Outcome = OutcomeApprove
	}
	// 10. 承認の後の一時許可・1日許可。L3 では書かない。
	if r.Tier != TierL3 {
		r.Write = grantTemporary
		if a.Choice == "day_allow" {
			r.Write = grantDay
		}
		if in.Written == factUnknown {
			return need(needWrite)
		}
		if in.Written == factNo {
			r.Stop = stopWrite
			return r
		}
	}
	r.Allow = true
	return r
}

// decideOptions は確認の選択肢の id（decisionOptions と同じ並び）。
func decideOptions(tier, classes int) []string {
	options := []string{"approve"}
	// The space grants replace the day permit where they apply (they
	// overlap and the day permit is broader); see decisionOptions.
	if classes > 0 {
		options = append(options, spaceOptions(tier)...)
	} else if longGrants(tier) {
		options = append(options, "day_allow")
	}
	return append(options, "reject")
}

// spaceOptions は「任せる」で選べる長さ。L3 と、決められないティアは10・20・30分だけ。
func spaceOptions(tier int) []string {
	if longGrants(tier) {
		return api.GuardSpaceOptions
	}
	return api.GuardSpaceShortOptions
}

// longGrants は、1時間以上任せてよい（1日許可も出してよい）ティアか。
func longGrants(tier int) bool {
	return tier == TierL1 || tier == TierL2
}

// fact は、IO で調べる事実。まだ調べていなければ factUnknown。
type fact uint8

const (
	factUnknown fact = iota
	factNo
	factYes
)

func factOf(b bool) fact {
	if b {
		return factYes
	}
	return factNo
}

// grantFact は、一時許可・1日許可の照合の結果（applyGrants）。
type grantFact string

const (
	grantUnknown   grantFact = ""
	grantNone      grantFact = "none"
	grantTemporary grantFact = "temporary"
	grantDay       grantFact = "day"
)

type decideNeed uint8

const (
	needNone        decideNeed = iota
	needVerdict                // 規則で判定する（Evaluate）
	needOuter                  // 外側のコマンドの承認（claim・行の承認）を問い合わせる
	needSpace                  // スペース許可が行の ask を全部覆うか（matchSpaceGrants）
	needSpaceImpact            // スペース許可の rm・mv の対象を数えられるか
	needGrant                  // 一時許可・1日許可（applyGrants）
	needL1Seen                 // 実行時の行の L1 を最近記録したか
	needLog                    // decisions.jsonl に記録する
	needSpaceRecord            // スペース許可で通したことを asks.jsonl に記録する
	needCount                  // 承認画面に出す影響を数える
	needAnswer                 // 判断待ちを作って返事を待つ
	needChanged                // 承認のあとで対象が変わったか数え直す
	needWrite                  // 一時許可・1日許可を書く
)

// 止めた理由。
const (
	stopMarker      = "marker"
	stopSpaceImpact = "space-impact"
	stopLog         = "log"
	stopRecord      = "record"
	stopBlock       = "block"
	stopDeny        = "deny"
	stopNoReason    = "no-reason"
	stopNoServer    = "no-server"
	stopBadTimeout  = "bad-timeout"
	stopAwait       = "await"
	stopExpired     = "expired"
	stopCancelled   = "cancelled"
	stopNotAnswered = "not-answered"
	stopEmpty       = "empty"
	stopChanged     = "changed"
	stopReject      = "reject"
	stopWrite       = "write"
)

// decideAnswer は、判断待ちの返事から decide が使う事実。
type decideAnswer struct {
	AwaitErr bool   // 判断待ちの作成・返事の待ちで通信に失敗した
	Created  bool   // AwaitErr のとき、判断待ちは作れていた
	Status   string // answered・expired・cancelled など
	Empty    bool   // 選択肢も文も無い返事
	Approval bool   // 選んだ選択肢の役割が approve（api.Decision.IsApproval）
	Choice   string // 選んだ選択肢の id
}

type decideInput struct {
	MarkerErr    bool // 印を読めなかった
	Active       bool // 印がある（guard の効いたペイン、または確認済みのペインの外）
	PolicyActive bool // 印の方針が有効
	Evaluated    bool // Decision・Tier が規則の判定で埋まっている
	Decision     string
	Tier         int // 規則の判定のティア（ask のときは範囲外を L3 にする）
	// 規則の判定が付けた AllowedBy・Suppressed（記録にそのまま残す）。
	AllowedBy, Suppressed string
	Record                bool
	OutsidePane           bool
	RuntimeLine           bool

	Outer         fact
	Space         fact
	SpaceImpact   fact
	SpaceRecorded fact
	Grant         grantFact
	L1Seen        fact
	Logged        fact

	ReasonValid     bool
	AwaitAvailable  bool
	TimeoutPositive bool
	Counted         fact
	Classes         int // スペース許可の class の数（選択肢に 12h/24h を出すか）
	Answer          *decideAnswer
	Changed         fact
	Written         fact
}

type decideResult struct {
	Need decideNeed
	// 今の判定（authorize が Verdict に写す）。
	Decision, AllowedBy, Suppressed string
	Tier                            int
	// Need が無いときの答え。
	Allow    bool
	Stop     string
	Inactive bool // 印・方針が無効なので判定しなかった
	Recorded bool // record モードなので通した
	Outcome  string
	Options  []string  // 人に聞くときの選択肢の id
	Write    grantFact // 承認の後に書く許可（temporary・day）
}

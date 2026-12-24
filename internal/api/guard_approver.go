package api

// MethodGuardApprover は、ほかのマシンへ署名つきで承認を届ける approver の操作（2026-12-14）。
// Op で操作を選ぶ:
//   - attest: 呼び出し元が登録済みブリッジ（の子孫）か、同じ回答に出された引換券を持つか（署名して
//     よいか）を返す。引換券は1回で無効になり、署名してよい文字（Text）が返る。
//   - hello: 接続してきたプロセスが配布している署名の Ikesu.app なら、合言葉（Proof）を返す。アプリは
//     同じ接続の続く要求に付ける（Request.Proof）。
//   - ticket: Ikesu.app にだけ、回答1つ（Decision・Option・Text）の引換券を出す。
//   - machine-id: このマシンの ID（署名の宛先）を返す。
//   - list: 信頼する approver の公開鍵の一覧を返す。
//   - trust: 公開鍵を信頼する（人の窓口からだけ。ペイン・job・端末の無いプロセスからは断る）。
//   - remove: 公開鍵を信頼から外す（ペイン・job の外からだけ）。
const MethodGuardApprover = "guard.approver"

type GuardApproverParams struct {
	Op    string `json:"op"`
	Key   string `json:"key,omitempty"`
	Label string `json:"label,omitempty"`
	// ticket と attest で、回答1つを決める。
	Decision string `json:"decision,omitempty"`
	Option   string `json:"option,omitempty"`
	Text     string `json:"text,omitempty"`
	Ticket   string `json:"ticket,omitempty"`
}

// GuardApprovalTicketEnv は、Ikesu.app が ikesu decision answer へ引換券を渡す環境変数。
const GuardApprovalTicketEnv = "IKESU_APPROVAL_TICKET"

type GuardApproverKey struct {
	Key         string `json:"key"`
	Label       string `json:"label,omitempty"`
	AddedUnixMS int64  `json:"added_unix_ms"`
}

type GuardApproverResult struct {
	Type      string             `json:"type"`
	Bridge    bool               `json:"bridge,omitempty"`
	MachineID string             `json:"machine_id,omitempty"`
	Keys      []GuardApproverKey `json:"keys,omitempty"`
	Changed   bool               `json:"changed,omitempty"`
	Ticket    string             `json:"ticket,omitempty"`
	Text      *string            `json:"text,omitempty"`
	Proof     string             `json:"proof,omitempty"`
}

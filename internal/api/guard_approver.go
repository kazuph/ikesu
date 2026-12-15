package api

// MethodGuardApprover は、ほかのマシンへ署名つきで承認を届ける approver の操作（2026-12-14）。
// Op で操作を選ぶ:
//   - attest: 呼び出し元が登録済みブリッジ（の子孫）か（署名してよいか）を返す。
//   - machine-id: このマシンの ID（署名の宛先）を返す。
//   - list: 信頼する approver の公開鍵の一覧を返す。
//   - trust: 公開鍵を信頼する（人の窓口からだけ。ペイン・job・端末の無いプロセスからは断る）。
//   - remove: 公開鍵を信頼から外す（ペイン・job の外からだけ）。
const MethodGuardApprover = "guard.approver"

type GuardApproverParams struct {
	Op    string `json:"op"`
	Key   string `json:"key,omitempty"`
	Label string `json:"label,omitempty"`
}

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
}

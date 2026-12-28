package agyview

import "testing"

// 2026-11-26 に実物の agy（1.5.17・1.5.18）のペインで見た、質問の下の行。
func TestTailAcceptsObservedStatusAndQuotaRows(t *testing.T) {
	const status = "esc to cancel                     auto · Gemini 4 Neon · high"
	for name, rows := range map[string][]string{
		"status only":          {status},
		"old quota with Argon": {status, "Gemini 5h 0% (1h) · wk 2% (6d) │ Claude/GPT 5h 0% (<1m) · wk 50% (2d) │ Argon wk 0% (6d)"},
		"quota without Argon":  {status, "Gemini 5h 3% (2h39m) · wk 6% (6d16h) │ Claude/GPT 5h 0% (<1m) · wk 50% (1d22h)"},
		"quota wrapped":        {status, "Gemini 5h 11% (<1m) · wk 3% (6d18h)", "Claude/GPT 5h 100% (<1m) · wk 50% (2d1h)"},
		"quota cut off":        {status, "Gemini 5h 19% (11m) · wk 6%", "Claude/GPT 5h 0% (<1m) · wk"},
		"quota not yet":        {status, "quota: --"},
		"cut after separator":  {status, "Gemini 5h 3% (2h33m) · wk 6% (6d16h) │"},
		"cut in next name":     {status, "Gemini 5h 3% (2h33m) · wk 6% (6d16h) │ Cl"},
		"cut at next name":     {status, "Gemini 5h 3% (2h33m) · wk 6% (6d16h) │ Claude/GPT"},
		"cut in next window":   {status, "Gemini 5h 3% (2h33m) · wk 6% (6d16h) │ Claude/GPT 5"},
		"status with tasks":    {"esc to cancel                  auto · Gemini 4 Neon · medium · 1 task(s) · /tasks", "Gemini 5h 2% (2h46m) · wk 5% (6d16h) │ Claude/GPT 5h 0% (<1m) · wk 50% (1d22h)"},
		"blank rows":           {"", status, "", "quota: --", ""},
		"status without mode":  {"esc to cancel                                       Gemini 4 Neon · high", "Gemini 5h 3% (2h36m) · wk 6% (6d16h) │ Claude/GPT 5h 0% (<1m) · wk 50% (1d22h)"},
		// 2026-12-15, p17: no reset time after a percentage that has none to show.
		"quota without reset times": {status, "Gemini 5h 77% (36m) · wk 35% (4d17h) │ Claude/GPT 5h 0% · wk 0%"},
		"quota all without reset":   {status, "Gemini 5h 0% · wk 0% │ Claude/GPT 5h 0% · wk 0% │ Argon wk 0%"},
		// 2026-12-28, agy 1.6.4: queued messages replace "esc to cancel" with the edit hint.
		"queued messages status":            {"  Press up to edit queued messages    auto · Gemini Neon · high · 1 task(s) · /tasks"},
		"queued messages status with quota": {"  Press up to edit queued messages    auto · Gemini Neon · high", "Gemini 5h 41% (2h31m) · wk 51% (1h17m) │ Claude/GPT 5h 0% · wk 0%"},
	} {
		if !Tail(rows) {
			t.Errorf("%s: rejected %q", name, rows)
		}
	}
}

func TestTailRejectsOtherRows(t *testing.T) {
	const status = "esc to cancel                     auto · Gemini 4 Neon · high"
	for name, rows := range map[string][]string{
		"no status":           {"Gemini 5h 3% (2h39m) · wk 6% (6d16h)"},
		"answer text below":   {status, "答え: ラーメン"},
		"prompt below":        {status, "> next question"},
		"too many quota rows": {status, "quota: --", "quota: --", "quota: --", "quota: --"},
		"other status":        {"? for shortcuts                   auto · Gemini 4 Neon · high"},
		"quota then text":     {status, "Gemini 5h 3% (2h39m) · wk 6% (6d16h)", "Thinking..."},
		"model name output":   {status, "Gemini finished"},
		"bare model names":    {status, "Argon"},
		"model then words":    {status, "Claude/GPT says hello"},
		"cut part alone":      {status, "Claude/GPT 5"},
		"words after a part":  {status, "Gemini 5h 3% (2h33m) · wk 6% (6d16h) │ Claude/GPT says"},
	} {
		if Tail(rows) {
			t.Errorf("%s: accepted %q", name, rows)
		}
	}
}

func TestHasCancelTail(t *testing.T) {
	const status = "esc to cancel                                                        auto · Orchestrator · Gemini 4 Neon · high"
	const quota = "Gemini 5h 33% (11m) · wk 39% (2d23h) │ Claude/GPT 5h 0% (<1m) · wk 0% (<1m)"

	for name, rows := range map[string][]string{
		"prompt box with status and quota": {
			"──────────────────────────────────────────────────",
			">",
			"──────────────────────────────────────────────────",
			status,
			quota,
		},
		"prompt box with task panel and wrapped quota": {
			"──────────────────────────────────────────────────",
			">",
			"──────────────────────────────────────────────────",
			"  ● [16:18:52] npm run storybook running",
			"──────────────────────────────────────────────────",
			status,
			"Gemini 5h 11% (<1m) · wk 3% (6d18h)",
			"Claude/GPT 5h 100% (<1m) · wk 50% (2d1h)",
		},
		"bare esc to cancel without quota": {
			"──────────",
			">",
			"──────────",
			"esc to cancel",
		},
	} {
		if !HasCancelTail(rows) {
			t.Errorf("%s: rejected %q", name, rows)
		}
	}

	for name, rows := range map[string][]string{
		"idle prompt": {
			"──────────",
			">",
			"──────────",
			"? for shortcuts                    auto · Orchestrator",
		},
		"question prompt": {
			"Question",
			"─────────────────────────────────────────────────────────────",
			"Question 1/1: どれにする？",
			"> 1. A",
			"  ↑/↓ Navigate · enter Select · esc Skip",
			status,
			quota,
		},
		"ordinary text below status": {
			"──────────",
			">",
			"──────────",
			status,
			"Gemini finished",
		},
		"trailing rule with nothing below": {
			"──────────",
			">",
			"──────────",
			"",
		},
		"no horizontal rule": {
			status,
			quota,
		},
	} {
		if HasCancelTail(rows) {
			t.Errorf("%s: accepted %q", name, rows)
		}
	}
}

func TestHasCurrentFooterAndWriteInOptionBlockForClippedPrompt(t *testing.T) {
	clipped := []string{
		"1. 推奨: sample-webapp の main から専用 worktree を切って",
		".claude/settings.json を修正する。",
		"2. 調査のみで終了する。",
		"",
		"> 1. (Recommended) 案1を実行",
		"extra line",
		"  2. 案2を実行",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel                          auto · Gemini 4 Neon · medium",
	}
	start, ok := HasWriteInOptionBlock(clipped[:len(clipped)-2])
	if !ok || start != 4 {
		t.Fatalf("HasWriteInOptionBlock = (%d, %v), want (4, true)", start, ok)
	}
	if !HasCurrentFooter(clipped) {
		t.Fatal("HasCurrentFooter rejected clipped 1/1 prompt with Write-in block")
	}

	brokenHeader := append([]string{"Question", "────────────────────────────", "", "Permission: blocked"}, clipped[3:]...)
	if HasCurrentFooter(brokenHeader) {
		t.Fatal("HasCurrentFooter accepted broken Question/Permission header")
	}

	missingWriteIn := []string{
		"> 1. Only option",
		"  2. Second option",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel",
	}
	if HasCurrentFooter(missingWriteIn) {
		t.Fatal("HasCurrentFooter accepted clipped prompt without Write-in...")
	}

	// Narrow 14-row viewport where option 1 scrolled above the top edge.
	topClippedOptions := []string{
		"  2. 2番目の案を選ぶ",
		"  3. 3番目の案を選ぶ",
		"  4. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"  Press up to edit queued messages    auto · Gemini Neon · high",
		"Gemini 5h 39% (2h35m) · wk 50% (1h21m) │ Claude/GPT 5h 0% · wk 0%",
	}
	if !HasCurrentFooter(topClippedOptions) {
		t.Fatal("HasCurrentFooter rejected top-clipped options ending with Write-in... and queued status")
	}

	// Unrelated prose above a partial numbered list must still be rejected.
	proseAbovePartial := []string{
		"Here is some unrelated output",
		"  2. 2番目の案を選ぶ",
		"  3. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel",
	}
	if HasCurrentFooter(proseAbovePartial) {
		t.Fatal("HasCurrentFooter accepted unrelated prose above partial option list")
	}

	// Huge option number must be rejected to prevent unbounded slice allocation.
	hugeNumber := []string{
		"  999999999. Write-in...",
		"",
		"  ↑/↓ Navigate · enter Select · esc Skip",
		"esc to cancel",
	}
	if _, _, _, ok := HasClippedWriteInOptionBlock(hugeNumber[:1]); ok {
		t.Fatal("HasClippedWriteInOptionBlock accepted huge option number")
	}
	if HasCurrentFooter(hugeNumber) {
		t.Fatal("HasCurrentFooter accepted huge option number")
	}
}

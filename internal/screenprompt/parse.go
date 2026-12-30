// Package screenprompt reads the public terminal forms documented in SPEC 工程6.
// The examples were observed in isolated real Claude Code and Codex sessions.
package screenprompt

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/kazuph/ikesu/internal/api"
)

type Prompt struct {
	MCPServer     string
	CodexQuestion bool
	AgyQuestion   bool
	// Truncated は、質問の先頭が画面の上に出て読めていないこと（Claude の質問の枠の上端が見えない）。
	Truncated       bool
	TextOpen        bool
	TextValue       string
	Final           bool
	editorSubmitAll bool
	Flow            string
	Question        int
	Total           int
	Params          api.DecisionCreateParams
	Keys            map[string]string
	Checked         map[string]bool
	Items           []string // arrow-navigation order, including the free input and progress row
	Cursor          int
	TextID          string
	Progress        int
	HasPreview      bool
	Preview         *string
	// SpaceToggle is set when the footer says Space toggles a check (Claude
	// Code's single multi-select question). Number keys are not relied on then.
	SpaceToggle bool
	// AskTabs is set for Claude Code 2.1.346+'s tab bar of several questions
	// ("Ask  Color ✔   Size   Submit"). Question is then a guess from the ✔
	// marks; the transcript gives the real index when it is readable.
	AskTabs bool
}

// A narrow pane drops "↑/↓ to navigate" and may wrap the rest of the footer.
var claudeEditorFooter = regexp.MustCompile(`(?i)(?:↑/↓\s+to\s+navigate\s*·\s*)?enter\s+to\s+submit\s*·\s*(?:ctrl\+g\s+to\s+edit\s+in\s+vim\s*·\s*)?esc\s+to\s+cancel\s*$`)

// Claude Code marks rows hidden above a tall question with "↑ 7 more lines",
// and can leave that row behind after the question gets shorter.
var moreLines = regexp.MustCompile(`^\s*[↑↓]\s*\d+\s+more\s+lines?\s*$`)
var askTabGap = regexp.MustCompile(`\s{2,}`)

var numberedQuestionLabel = regexp.MustCompile(`^Question [0-9]+/[0-9]+$`)
var numbered = regexp.MustCompile(`^\s*([❯›>]?)\s*(\d+)[.)]\s+(.*)$`)
var checkbox = regexp.MustCompile(`^\[([ ✔✓xX])\]\s*(.*)$`)
var shortcut = regexp.MustCompile(`\((esc|[[:alnum:]])\)`)
var tabs = regexp.MustCompile(`([☐☒☑✔])\s*([^☐☒☑✔←→]+)`)
var toolCall = regexp.MustCompile(`^⏺\s*[[:alnum:]_]+\(`)
var glued = regexp.MustCompile(`\S( {2,})\S`)

// FinalLabel names the review screen that submits the answers of several questions.
const FinalLabel = "最終確認"

// A damaged partial read still has option rows; an idle/empty screen is not a prompt.
func HasOptionRows(lines []string) bool {
	for _, line := range lines {
		if numbered.MatchString(line) {
			return true
		}
	}
	return parseMCP(lines) != nil
}

// Full-width highlight padding can join two painted rows in the logical screen.
func unglue(lines []string) []string {
	var out []string
	for _, line := range lines {
		if at := strings.Index(line, "──"); at >= 0 && solidRule(line[at:]) && numbered.MatchString(line[:at]) {
			out = append(out, line[:at], line[at:])
			continue
		}
		if !numbered.MatchString(line) {
			out = append(out, line)
			continue
		}
		for {
			m := glued.FindStringSubmatchIndex(line)
			if m == nil {
				break
			}
			at, end := m[2], m[3]
			out = append(out, line[:at])
			line = line[end:]
			// Restore indentation so a continuation remains a description.
			if !numbered.MatchString(line) {
				line = "  " + line
			}
		}
		out = append(out, line)
	}
	return out
}

// Claude renders a single AskUserQuestion header above the question body.
// It stays visible when the horizontal rule scrolls off a narrow terminal.
func AskHeader(params api.DecisionCreateParams) string {
	if params.QuestionLabel == nil {
		return ""
	}
	name, ok := strings.CutPrefix(*params.QuestionLabel, "Ask · ")
	if !ok {
		return ""
	}
	return strings.TrimSpace(name)
}

func Parse(agent string, screen []string) *Prompt {
	return ParseWithTextID(agent, screen, "")
}

// During input delivery a previously observed free row can display entered
// text instead of its placeholder; that row retains its original identity.
// TruncatedNotice は、質問の先頭を画面から取り込めなかったときに質問の頭へ付ける文。
const TruncatedNotice = "（この質問は長く、先頭の部分が画面の外に出ていて取り込めませんでした。全文は AI のペインで確かめてください）"

func ParseWithTextID(agent string, screen []string, textID string) *Prompt {
	if agent == "agy" {
		return parseAgy(screen)
	}
	if agent != "claude" && agent != "codex" && agent != "devin" {
		return nil
	}
	if agent == "claude" {
		if p := parseMCP(screen); p != nil {
			presentQuestion(p)
			return p
		}
	}
	codexLabel, codexBody := "", ""
	if agent == "codex" {
		screen, codexLabel, codexBody = codexQuestionScreen(screen)
	}
	whole := len(screen)
	screen = currentQuestionLines(screen)
	// 前の質問などを切り落としたなら、今の質問の上端は画面の中にある。
	cutAbove := len(screen) != whole
	originalScreen := screen
	screen, notice := cleanNotice(screen)
	columns := screenColumns(screen)
	plain, preview, hasPreview := extractPreview(screen)
	lines := unglue(mergeCommandRows(plain, columns, agent == "claude"))
	positional, chatID := positionalTextIDs(lines)
	if textID == "" {
		textID = positional
	}
	first := -1
	for i, line := range lines {
		if m := numbered.FindStringSubmatch(line); m != nil && (first < 0 || m[2] == "1") {
			first = i
		}
	}
	if first < 0 {
		return nil
	}
	if agent == "claude" && inputBoxBelow(lines[first:]) {
		return nil
	}
	start := 0
	for i := 0; i < first; i++ {
		if solidRule(lines[i]) {
			start = i + 1
		}
	}
	p := &Prompt{Keys: map[string]string{}, Checked: map[string]bool{}, Cursor: -1, Progress: -1, HasPreview: hasPreview, Preview: preview}
	p.Params.Kind = "agent_prompt"
	askUserQuestion := codexLabel != ""
	if codexLabel != "" {
		p.CodexQuestion = true
		p.TextOpen = codexNotesOpen(screen)
		p.Params.QuestionLabel = &codexLabel
		if codexBody != "" {
			p.Params.Body = &codexBody
		}
	}
	var title []string
	// 枠の上端（横線）か、質問の見出し（☐ や ← Submit の行）が見えていれば、質問は先頭から画面にある。
	header := start > 0
	var askTabs []string
	for i := start; i < first; i++ {
		physical := lines[i]
		line := strings.TrimSpace(physical)
		if line == "" {
			title = append(title, "")
			continue
		}
		if agent == "claude" && askTabs == nil {
			if names, done, rows := claudeAskTabs(lines[i:first]); rows > 0 {
				askUserQuestion, header, askTabs, p.AskTabs = true, true, names, true
				p.Flow, p.Question, p.Total = strings.Join(names, "\x00"), claudeAskCurrent(done, lines[first:]), len(names)
				p.SetAskQuestion(p.Question)
				i += rows - 1
				continue
			}
		}
		if (strings.Contains(line, "←") && strings.Contains(line, "Submit")) || ((strings.Contains(line, "☐ ") || strings.Contains(line, "☒ ") || strings.Contains(line, "☑ ")) && strings.Contains(line, "✔ Submit")) {
			askUserQuestion = true
			p.Params.QuestionLabel = questionLabel(line)
			p.Params.Body = p.Params.QuestionLabel
			p.Flow, p.Question, p.Total = flowTabs(line)
			header = true
			continue
		}
		if strings.HasPrefix(line, "☐ ") || strings.HasPrefix(line, "☒ ") {
			askUserQuestion = true
			header = true
			continue
		}
		if strings.Trim(line, "╌") == "" {
			continue
		}
		if strings.HasPrefix(line, "⏺") {
			continue
		}
		title = append(title, physical)
	}
	// A standalone Ask heading identifies a complete question even without
	// the top rule. Keep it as text if no question follows it.
	if agent == "claude" && p.Params.QuestionLabel == nil {
		for i, row := range title {
			line := strings.TrimSpace(row)
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, "Ask · ") && strings.TrimSpace(strings.Join(title[i+1:], "")) != "" {
				p.Params.QuestionLabel = &line
				title = title[i+1:]
				header = true
			}
			break
		}
	}
	p.Params.Title = questionParagraphs(title, columns)
	if p.Params.Title == "" {
		return nil
	}
	if agent == "claude" && !header && !cutAbove && start == 0 && first > 0 && strings.TrimSpace(lines[0]) != "" {
		// 長い質問は先頭が画面の上へ流れて読めない。読めなかったことを質問の頭に書いて知らせる（Issue #52）。
		p.Truncated = true
		p.Params.Title = TruncatedNotice + "\n\n" + p.Params.Title
	}
	lowerTitle := strings.ToLower(p.Params.Title)
	for _, word := range []string{"proceed", "permission", "trust", "run the following", "run this command", "allow", "確認", "承認", "許可"} {
		if !askUserQuestion && strings.Contains(lowerTitle, word) {
			p.Params.Kind = "tool_permission"
		}
	}
	if notice != "" {
		body := notice
		if p.Params.Body != nil {
			body = *p.Params.Body + "\n" + body
		}
		p.Params.Body = &body
	}
	// In the single Ask editor the last selected row contains private text
	// instead of "Type something". Never turn it into another option.
	if (AskHeader(p.Params) != "" || askTabs != nil) && claudeEditorFooter.MatchString(strings.Join(lines[first:], "\n")) {
		for i := len(lines) - 1; i > first; i-- {
			m := numbered.FindStringSubmatch(lines[i])
			if m == nil {
				continue
			}
			if m[1] != "" && !strings.HasPrefix(strings.ToLower(m[3]), "type something") {
				textID = m[2]
				p.TextOpen = true
			}
			break
		}
	}
	lastOption := -1
	previousDescription := ""
	seen := map[string]bool{}
	for index, line := range lines[first:] {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "Notes: press") || moreLines.MatchString(trim) {
			lastOption = -1
			continue
		}
		m := numbered.FindStringSubmatch(line)
		if m != nil {
			id, label := m[2], strings.TrimSpace(m[3])
			if seen[id] {
				return nil
			}
			seen[id] = true
			checked := checkbox.FindStringSubmatch(label)
			if checked != nil {
				p.Params.MultiSelect = true
				p.Checked[id] = checked[1] != " "
				label = checked[2]
			}
			if askTabs != nil {
				// A question opened again from its tab marks the earlier answer.
				label = strings.TrimSuffix(label, " ✔")
			}
			free := p.CodexQuestion && strings.HasPrefix(strings.ToLower(label), "none of the above") || id == textID || id == chatID || strings.HasPrefix(strings.ToLower(label), "type something") || strings.HasPrefix(strings.ToLower(label), "chat about this")
			lastOption = -1
			if free {
				p.Params.AllowText = true
				askUserQuestion = true
				if p.TextID == "" {
					p.TextID = id
					p.Items = append(p.Items, id)
				}
			} else {
				role := "other"
				if strings.EqualFold(label, "Cancel") {
					role = "reject"
				}
				if p.Params.Kind == "tool_permission" {
					l := strings.ToLower(label)
					if strings.HasPrefix(l, "yes") || strings.HasPrefix(l, "allow") || strings.HasPrefix(l, "accept") {
						role = "approve"
					}
					if strings.HasPrefix(l, "no") || strings.HasPrefix(l, "deny") || strings.HasPrefix(l, "reject") {
						role = "reject"
					}
				}
				p.Params.Options = append(p.Params.Options, api.DecisionOption{ID: id, Label: label, Role: role})
				lastOption = len(p.Params.Options) - 1
				p.Items = append(p.Items, id)
			}
			if m[1] != "" {
				p.Cursor = len(p.Items) - 1
			}
			continue
		}
		progress := strings.TrimSpace(strings.TrimLeft(trim, "❯›>"))
		if progress == "Next" || progress == "Submit" {
			p.Progress = len(p.Items)
			p.Items = append(p.Items, "progress")
			lastOption = -1
			if strings.HasPrefix(trim, "❯") || strings.HasPrefix(trim, "›") || strings.HasPrefix(trim, ">") {
				p.Cursor = p.Progress
			}
			continue
		}
		if lower := strings.ToLower(trim); strings.Contains(lower, "enter to") || strings.Contains(lower, "esc to") || strings.Contains(lower, "space to toggle") && strings.Contains(lower, "to navigate") {
			// The footer can be drawn on more than one line; read all of it.
			p.SpaceToggle = p.Params.MultiSelect && strings.Contains(strings.ToLower(strings.Join(lines[first+index:], " ")), "space to toggle")
			break
		}
		if trim == "" || solidRule(trim) || strings.HasPrefix(trim, "╌") {
			lastOption = -1
			continue
		}
		if lastOption >= 0 && len(line) > 0 && unicode.IsSpace([]rune(line)[0]) {
			o := &p.Params.Options[lastOption]
			value := trim
			if o.Description != nil {
				value = *o.Description + wrappedSeparator(previousDescription, line, columns) + trim
			}
			o.Description = &value
			previousDescription = line
		}
	}
	if len(p.Params.Options) == 0 || p.CodexQuestion && (p.TextID == "" || !codexQuestionComplete(screen)) {
		return nil
	}
	if askUserQuestion {
		p.Params.Kind = "agent_prompt"
	} else if p.Params.Kind == "tool_permission" {
		for i := first - 1; i >= 0; i-- {
			if strings.HasPrefix(strings.TrimSpace(lines[i]), "⏺") {
				if toolCall.MatchString(strings.TrimSpace(lines[i])) {
					p.Params.Title = strings.TrimSpace(lines[i]) + " " + p.Params.Title
				}
				break
			}
		}
	}
	p.Final = finalPrompt(p)
	for _, o := range p.Params.Options {
		key := o.ID
		if p.Params.Kind == "tool_permission" {
			text := o.Label
			if o.Description != nil {
				text += " " + *o.Description
			}
			if m := shortcut.FindStringSubmatch(strings.ToLower(text)); m != nil {
				key = m[1]
				if key == "esc" {
					key = "\x1b"
				}
			}
		}
		p.Keys[o.ID] = key
	}
	if p.HasPreview && p.Cursor >= 0 && p.Cursor < len(p.Items) {
		for i := range p.Params.Options {
			o := &p.Params.Options[i]
			if o.ID == p.Items[p.Cursor] {
				o.Preview = p.Preview
			} else {
				o.PreviewUnavailable = true
			}
		}
	}
	if agent == "claude" && p.Params.Kind == "tool_permission" {
		if origin, timeout := claudeCommand(originalScreen); origin != nil {
			p.Params.Origin, p.Params.TimeoutMS = origin, timeout
			p.Params.AllowText = true
			p.Params.Title = origin.Tool
			body := strings.Join([]string{origin.Tool, origin.Explanation, "画面の表示どおり（折り返しを含む）", origin.Command, origin.Warning}, "\n")
			p.Params.Body = &body
		}
	}
	presentQuestion(p)
	return p
}

// SetAskQuestion sets the question of a flow of several (-1 for the review
// screen) and its label "質問 i/N header". The label is not part of Signature.
func (p *Prompt) SetAskQuestion(question int) {
	names := strings.Split(p.Flow, "\x00")
	if p.Flow == "" || question >= len(names) {
		return
	}
	p.Question = question
	label := FinalLabel
	if question >= 0 {
		label = "質問 " + strconv.Itoa(question+1) + "/" + strconv.Itoa(len(names)) + " " + names[question]
	}
	if p.Params.Body == nil || p.Params.QuestionLabel != nil && *p.Params.Body == *p.Params.QuestionLabel {
		p.Params.Body = &label
	}
	p.Params.QuestionLabel = &label
}

// FlowHeader is the tab header of the question shown in a flow of several.
func (p *Prompt) FlowHeader() string {
	names := strings.Split(p.Flow, "\x00")
	if p.Flow == "" || p.Question < 0 || p.Question >= len(names) {
		return ""
	}
	return names[p.Question]
}

// claudeAskTabs reads the tab bar of a Claude Code 2.1.346+ Ask with several
// questions: "Ask  Color ✔   Size   Submit". A ✔ marks an answered question.
// A narrow pane wraps the tabs onto up to four following rows. It returns the
// question headers, whether each is answered, and the rows the bar used.
func claudeAskTabs(lines []string) ([]string, []bool, int) {
	text, ok := strings.CutPrefix(strings.TrimSpace(lines[0]), "Ask  ")
	if !ok {
		return nil, nil, 0
	}
	rows := 1
	for !strings.HasSuffix(text, "  Submit") && text != "Submit" {
		if rows == len(lines) || rows > 4 || strings.TrimSpace(lines[rows]) == "" || !unicode.IsSpace([]rune(lines[rows])[0]) {
			return nil, nil, 0
		}
		text += "  " + strings.TrimSpace(lines[rows])
		rows++
	}
	tabs := askTabGap.Split(strings.TrimSpace(text), -1)
	var names []string
	var done []bool
	for _, tab := range tabs[:len(tabs)-1] {
		name, answered := strings.CutSuffix(tab, " ✔")
		if name == "" || name == "Submit" {
			return nil, nil, 0
		}
		names, done = append(names, name), append(done, answered)
	}
	if len(names) == 0 {
		return nil, nil, 0
	}
	return names, done, rows
}

// claudeAskCurrent finds the question an Ask tab bar is showing. The bar
// marks the current tab only by reverse video, which the screen text loses.
// Answering moves to the first unanswered question; a question showing an
// answer (an option marked ✔, or a checked box) is the answered one just
// before it. The review screen (Submit answers / Cancel) is -1.
func claudeAskCurrent(done []bool, rows []string) int {
	shown, review := false, true
	for _, row := range rows {
		m := numbered.FindStringSubmatch(row)
		if m == nil {
			continue
		}
		label := strings.TrimSpace(m[3])
		if c := checkbox.FindStringSubmatch(label); c != nil {
			shown = shown || c[1] != " "
			label = c[2]
		}
		shown = shown || strings.HasSuffix(label, " ✔")
		review = review && (label == "Submit answers" || label == "Cancel")
	}
	if review {
		return -1
	}
	next := len(done)
	for i, answered := range done {
		if !answered {
			next = i
			break
		}
	}
	if shown {
		next--
	}
	if next >= len(done) {
		return -1
	}
	return max(next, 0)
}

// inputBoxBelow reports Claude's message box under a numbered list: a line
// starting with the cursor between two rules. A question takes the place of
// that box, so the list above it is part of a finished reply.
func inputBoxBelow(lines []string) bool {
	for i := 1; i+1 < len(lines); i++ {
		if !solidRule(lines[i-1]) || !strings.HasPrefix(strings.TrimSpace(lines[i]), "❯") || numbered.MatchString(lines[i]) {
			continue
		}
		// A message being written can take several lines.
		for _, line := range lines[i+1:] {
			if numbered.MatchString(line) {
				break
			}
			if solidRule(line) {
				return true
			}
		}
	}
	return false
}

func solidRule(s string) bool {
	s = strings.TrimSpace(s)
	return strings.HasPrefix(s, "─") && strings.Trim(s, "─") == ""
}

func questionLabel(line string) *string {
	matches := tabs.FindAllStringSubmatch(line, -1)
	var names []string
	current := -1
	for _, m := range matches {
		name := strings.TrimSpace(m[2])
		if name == "Submit" {
			continue
		}
		if current < 0 && m[1] == "☐" {
			current = len(names)
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil
	}
	label := FinalLabel
	if current >= 0 {
		label = "質問 " + strconv.Itoa(current+1) + "/" + strconv.Itoa(len(names)) + " " + names[current]
	}
	return &label
}

func (p *Prompt) Signature() string {
	type option struct {
		ID, Label   string
		Description *string
	}
	options := []option{}
	for _, o := range p.Params.Options {
		var description *string
		if o.Description != nil {
			value := stableText(*o.Description)
			description = &value
		}
		options = append(options, option{o.ID, stableText(o.Label), description})
	}
	var label *string
	if p.Params.QuestionLabel != nil && (AskHeader(p.Params) != "" || codexQuestionHeader.MatchString(*p.Params.QuestionLabel) || numberedQuestionLabel.MatchString(*p.Params.QuestionLabel)) {
		label = p.Params.QuestionLabel
	}
	command, tool, warning, columns := "", "", "", 0
	if p.Params.Origin != nil && p.Params.Origin.Tool != "" {
		tool, command, warning = p.Params.Origin.Tool, p.Params.Origin.Command, p.Params.Origin.Warning
		columns = p.Params.Origin.ScreenColumns
	}
	data, _ := json.Marshal(struct {
		MCPServer              string  `json:",omitempty"`
		QuestionLabel          *string `json:",omitempty"`
		Title                  string
		Tool                   string `json:",omitempty"`
		Command                string `json:",omitempty"`
		Warning                string `json:",omitempty"`
		ScreenColumns          int    `json:",omitempty"`
		Options                []option
		AllowText, MultiSelect bool
	}{p.MCPServer, label, questionIdentity(p.Params), tool, command, warning, columns, options, p.Params.AllowText, p.Params.MultiSelect})
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func FromDecision(d api.Decision) string {
	server := ""
	if d.Origin != nil {
		_, server, _ = strings.Cut(d.Origin.Agent, mcpOriginSeparator)
		server = strings.TrimSuffix(server, "”")
	}
	return (&Prompt{MCPServer: server, Params: api.DecisionCreateParams{Title: d.Title, Body: d.Body, Origin: d.Origin, Options: d.Options, AllowText: d.AllowText, MultiSelect: d.MultiSelect, QuestionLabel: d.QuestionLabel}}).Signature()
}

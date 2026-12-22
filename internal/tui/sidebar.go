package tui

import (
	"fmt"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/kazuph/ikesu/internal/api"
	"github.com/kazuph/ikesu/internal/config"
	"github.com/kazuph/ikesu/internal/input"
	"github.com/kazuph/ikesu/internal/model"
	"github.com/kazuph/ikesu/internal/render"
	"github.com/kazuph/ikesu/internal/sidebarplugin"
	"slices"
	"strings"
	"time"
)

// SetGuardRoot は、このサーバーのペインの guard の作業フォルダを置く場所。セッションごとに分ける（Issue #67）。
func (a *App) SetGuardRoot(root string) { a.guardRoot = root }

func (a *App) SetSidebarConfig(c config.Config, startup bool) {
	a.sup.SetGraphics(c.Experimental.KittyGraphics)
	a.sup.SetShell(c.Terminal.DefaultShell, c.Terminal.ShellMode)
	root := a.guardRoot
	if root == "" {
		root = api.StateDir()
	}
	a.sup.SetGuard(c.GuardConfig(), root)
	a.sup.SetScrollbackBytes(c)
	a.setSidebarConfig(c, startup)
}

func (a *App) setSidebarConfig(c config.Config, startup bool) {
	teamsChanged := c.ClaudeTeamsEnabled() != a.sidebarConfig.ClaudeTeamsEnabled()
	a.sidebarConfig = c
	if a.viewerOwner == nil {
		a.updateSidebarPanel()
		if !c.ClaudeTeamsEnabled() {
			for pid := range a.claudeTeamRoots {
				a.forgetClaudeTeam(pid)
			}
		}
		if teamsChanged {
			// Re-evaluate leads that have produced no output since the reload.
			a.paneActivity().initialized = false
		}
	}
	a.st.PhoneTabRows = c.UI.NativeMenus
	if enabled := c.UI.Toast.Clipboard.Enabled; enabled != nil && !*enabled {
		a.copied = ""
	}
	a.st.PaneGaps = c.UI.PaneGaps == nil || *c.UI.PaneGaps
	a.st.SidebarCollapsedHidden = c.UI.SidebarCollapsedMode == "hidden"
	a.setStartupConfigWarning(c.Warnings)
	a.BeginHostTheme()
	p := render.ConfigPalette(c)
	a.panePalette = &p
	a.st.MobileWidthThreshold = c.MobileWidthThreshold()
	lo, hi, n, err := c.SidebarBounds()
	a.st.SidebarMin, a.st.SidebarMax, a.st.SidebarDefault = lo, hi, n
	if !a.st.SidebarManual {
		a.st.SidebarSize = n
	}
	if !a.st.RightSidebarManual {
		a.st.RightSidebarSize = 0
		if c.UI.RightSidebarWidth != nil {
			a.st.RightSidebarSize = max(lo, min(hi, *c.UI.RightSidebarWidth))
		}
	}
	a.st.WorkspaceDensity = c.WorkspaceDensity()
	a.st.AgentScope = c.AgentScope()
	if startup && c.UI.SidebarStartCollapsed {
		a.st.SidebarVisible = false
	}
	// スマホのアプリの画面（ネイティブのメニューを使うクライアント）では、右のエージェントの一覧を出さない。
	// 狭い画面を端末に使い、エージェントはアプリの判断待ちの一覧で見る。
	if startup && c.UI.NativeMenus {
		a.st.RightSidebarMode = "hidden"
	}
	if err != nil {
		a.worktreeError(err)
	}
	a.dirty = true
}

func (a *App) setStartupConfigWarning(warnings []string) {
	message := ""
	for _, warning := range warnings {
		if strings.Contains(warning, "unsupported:") {
			key := strings.SplitN(warning, ":", 2)[0]
			message = "config.toml: " + key + " unsupported; ikesu config check"
			break
		}
		if !a.serverUI {
			if strings.HasPrefix(warning, "invalid keybinding:") {
				if message == "" {
					message = "config.toml; ikesu config check"
				}
			} else {
				message = "config.toml invalid; using defaults; ikesu config check"
			}
		}
	}
	a.SetConfigWarning(message)
	a.configWarningBanner = message != ""
}
func (a *App) sidebarPreset(p string) {
	lo, hi, normal := a.st.SidebarBounds()
	switch p {
	case "narrow":
		a.st.SidebarPresetActive = true
		a.st.RightSidebarSize = lo
		a.st.RightSidebarManual = true
	case "normal":
		a.st.SidebarPresetActive = true
		a.st.RightSidebarSize = normal
		if width := a.sidebarConfig.UI.RightSidebarWidth; width != nil {
			a.st.RightSidebarSize = max(lo, min(hi, *width))
		}
		a.st.RightSidebarManual = false
	case "wide":
		a.st.SidebarPresetActive = true
		a.st.RightSidebarSize = hi
		a.st.RightSidebarManual = true
	}
	_ = a.exec(model.CmdSidebarPreset{Preset: p})
	a.saveViewPreferences()
}
func (a *App) cycleWorkspace(dir int) {
	order := a.visibleWorkspaceOrder()
	if len(order) == 0 {
		return
	}
	at := -1
	for i, w := range order {
		if w == a.st.Active {
			at = i
			break
		}
	}
	if at < 0 {
		if dir > 0 {
			at = -1
		} else {
			at = 0
		}
	}
	_ = a.exec(model.CmdSelectWorkspace{Index: order[(at+dir+len(order))%len(order)]})
}

func (a *App) visibleWorkspaceOrder() []int {
	order := make([]int, 0, len(a.st.Workspaces))
	hq := -1
	for i, ws := range a.st.Workspaces {
		if a.isOyagoiWorkspace(ws) {
			hq = i
			if !a.oyagoiCollapsed {
				order = append(order, i)
			}
			break
		}
	}
	for _, i := range a.st.VisibleWorkspaceOrder() {
		if i != hq {
			order = append(order, i)
		}
	}
	return order
}
func (a *App) DuplicateWorkspace(index int, focus bool) (int, error) {
	if index < 0 || index >= len(a.st.Workspaces) {
		return -1, fmt.Errorf("workspace not found")
	}
	original := a.st.ActiveWorkspace().ID
	a.lastSpawnError = nil
	cwds := map[int]string{}
	for _, t := range a.st.Workspaces[index].Tabs {
		for _, id := range t.Layout.PaneIDs() {
			if p := a.sup.Get(id); p != nil {
				cwds[id] = p.SpawnCwd()
			}
		}
	}
	if err := a.exec(model.CmdDuplicateWorkspace{Index: index, Focus: focus, Cwds: cwds}); err != nil {
		return -1, err
	}
	if a.lastSpawnError != nil {
		err := a.lastSpawnError
		a.execWithoutClosedRecord(model.CmdCloseWorkspace{Index: len(a.st.Workspaces) - 1})
		for i, w := range a.st.Workspaces {
			if w.ID == original {
				_ = a.exec(model.CmdSelectWorkspace{Index: i})
				break
			}
		}
		return -1, err
	}
	return len(a.st.Workspaces) - 1, nil
}
func (a *App) setSection(index int, section model.Section) {
	_ = a.exec(model.CmdSetSection{Index: index, Section: section})
	a.sidebarScroll = 0
}
func (a *App) toggleSection(section model.Section) {
	_ = a.exec(model.CmdToggleSection{Section: section})
	a.sidebarScroll = 0
}
func (a *App) newSectionWorkspace(section model.Section) {
	a.newWorkspaceInSection(section)
}
func (a *App) toggleSidebarSetting(density bool) {
	key, value := "agent_panel_scope", "sort"
	if a.st.AgentScope == "sort" {
		value = "all"
	}
	if density {
		key = "workspace_panel_density"
		value = render.NextWorkspaceDensity(a.st.WorkspaceDensity)
	}
	var edit config.Edit
	if density {
		edit = config.Edit{Kind: "sidebar", Key: key, Value: value}
	} else {
		sort := "spaces"
		if value == "sort" {
			sort = "priority"
		}
		edit = config.Edit{Kind: "agent_sort", Value: sort}
	}
	a.editConfiguration(edit, func(c config.Config, err error) {
		if err != nil {
			a.worktreeError(err)
			return
		}
		if density {
			a.sidebarConfig.UI.WorkspacePanelDensity = c.UI.WorkspacePanelDensity
			a.st.WorkspaceDensity = c.WorkspaceDensity()
		} else {
			a.sidebarConfig.UI.AgentPanelSort = c.UI.AgentPanelSort
			a.sidebarConfig.UI.AgentPanelScope = c.UI.AgentPanelScope
			a.st.AgentScope = c.AgentScope()
			a.agentScroll = 0
		}
		a.sidebarScroll = 0
		a.changed()
		a.dirty = true
	})
}
func (a *App) duplicateDialog(index int) {
	if _, err := a.DuplicateWorkspace(index, true); err != nil {
		a.dialog = &uiDialog{d: render.Dialog{Title: "duplicate workspace failed: " + err.Error(), Confirm: "OK", Cancel: "close"}, run: func(*App) {}}
	}
}

func (a *App) renameWorkspaceDialog(index int) {
	name := render.WorkspaceDisplayName(a.st.Workspaces[index], a.paneSnaps())
	a.dialog = &uiDialog{input: &name, d: render.Dialog{Title: "Rename workspace", Input: name, InputCursor: len([]rune(name)), InputEdit: true, Confirm: "rename", Cancel: "cancel"}, run: func(a *App) { _ = a.exec(model.CmdRenameWorkspace{Index: index, Name: name}) }}
}
func (a *App) newTabNameDialog() {
	w := a.st.ActiveWorkspace()
	if w == nil {
		return
	}
	defaultName := fmt.Sprint(len(w.Tabs) + 1)
	name := defaultName
	a.dialog = &uiDialog{input: &name, replaceDefault: true, d: render.Dialog{Title: "New tab", Input: name, InputCursor: len([]rune(name)), InputEdit: true, Confirm: "create", Cancel: "cancel"}, run: func(a *App) {
		_ = a.exec(model.CmdNewTab{Workspace: a.st.Active})
		w := a.st.ActiveWorkspace()
		if w != nil && name != defaultName {
			_ = a.exec(model.CmdRenameTab{Workspace: a.st.Active, Tab: w.ActiveTab, Label: name})
		}
	}}
}
func (a *App) reloadSidebarConfig() {
	a.editConfiguration(config.Edit{Kind: "reload"}, func(c config.Config, err error) {
		if err != nil {
			a.SetConfigWarning(err.Error())
			a.worktreeError(err)
			return
		}
		a.ApplyReloadedConfig(c)
	})
}
func (a *App) SetWorkspaceTokenSource(source func(int) map[string]string) {
	a.workspaceTokenSource = source
}

// CloseWorkspace returns the replacement-shell error when the last workspace must remain open.
func (a *App) CloseWorkspace(index int) error {
	a.lastSpawnError = nil
	_ = a.exec(model.CmdCloseWorkspace{Index: index})
	return a.lastSpawnError
}

// sidebarStop is one place ⌘J/⌘K stops at in the left sidebar: a section
// heading (section set) or a space (workspace index).
type sidebarStop struct {
	section   model.Section
	workspace int
}

// sidebarStops lists the section headings and the spaces they show, in
// the order the sidebar draws them. A folded heading stays so Enter can
// open it again.
func (a *App) sidebarStops() []sidebarStop {
	var stops []sidebarStop
	for i, ws := range a.st.Workspaces {
		if a.isOyagoiWorkspace(ws) {
			if !a.oyagoiCollapsed {
				stops = append(stops, sidebarStop{workspace: i})
			}
			break
		}
	}
	// A heading that is not on screen must not take Enter.
	headings := !a.st.Mobile() && a.st.SidebarVisible && a.st.SidebarArea().W >= model.SidebarMinDefault
	for _, sec := range model.SectionOrder {
		var spaces []sidebarStop
		for i, ws := range a.st.Workspaces {
			if ws.SidebarSection() != sec || a.st.WorktreeHidden(i) || a.isOyagoiWorkspace(ws) {
				continue
			}
			spaces = append(spaces, sidebarStop{workspace: i})
		}
		if len(spaces) == 0 {
			continue
		}
		if headings {
			stops = append(stops, sidebarStop{section: sec, workspace: -1})
		}
		if !a.st.CollapsedSections[sec] {
			stops = append(stops, spaces...)
		}
	}
	// The plugin headings at the bottom (マシン, usage, ...) come last, on a
	// display that can show which one is chosen.
	if a.viewerContext == nil || a.viewerContext.panelKeys {
		for _, key := range a.panelHeadingKeys(headings) {
			stops = append(stops, sidebarStop{section: panelFocus(key), workspace: -1})
		}
	}
	return stops
}

// panelFocusPrefix marks a plugin heading in sidebarHeadingFocus, which
// otherwise holds a section. No section name starts with NUL, so the two
// never meet, and every key that leaves a section heading leaves this too.
const panelFocusPrefix = "\x00panel:"

func panelFocus(key string) model.Section { return model.Section(panelFocusPrefix + key) }

// panelFocusKey is the plugin Key of a plugin heading focus.
func panelFocusKey(focus model.Section) (string, bool) {
	return strings.CutPrefix(string(focus), panelFocusPrefix)
}

// panelHeadingKeys lists the plugin headings on screen, left panel first
// (when left, the left sidebar's headings are shown), in drawing order. The
// right panel stands on its own: it is drawn whenever the right sidebar is.
func (a *App) panelHeadingKeys(left bool) []string {
	if a.panel == nil || a.st.Mobile() {
		return nil
	}
	var headings []render.SidebarPanelHeading
	if left {
		headings = render.SidebarPanelLayout(a.st, a.sidebarPanel(sidebarplugin.Left))
	}
	if right := a.sidebarPanel(sidebarplugin.Right); right != nil {
		headings = append(headings, render.SidebarPanelHeadings(right, render.RightSidebarPanelRect(a.st, right))...)
	}
	var keys []string
	for _, h := range headings {
		if strings.TrimSpace(h.Key) != "" && h.Rect.W > 0 && h.Rect.H > 0 {
			keys = append(keys, h.Key)
		}
	}
	return keys
}

// togglePanelSection folds or opens a plugin's section, as clicking its
// heading does.
func (a *App) togglePanelSection(key string) {
	if a.panel == nil || !slices.ContainsFunc(a.panel.plugins, func(it sidebarplugin.Item) bool { return it.File == key }) {
		return
	}
	if a.panel.collapsed == nil {
		a.panel.collapsed = map[string]bool{}
	}
	a.panel.collapsed[key] = !a.panel.collapsed[key]
	a.dirty = true
}

// sectionKeyFocus is the section heading ⌘J/⌘K rests on ("" on a plugin heading).
func (a *App) sectionKeyFocus() model.Section {
	if _, ok := panelFocusKey(a.sidebarHeadingFocus); ok {
		return ""
	}
	return a.sidebarHeadingFocus
}

// panelKeyFocus is the plugin heading ⌘J/⌘K rests on.
func (a *App) panelKeyFocus() string {
	key, _ := panelFocusKey(a.sidebarHeadingFocus)
	return key
}

// cycleSidebarStop moves to the next or previous stop. A space is selected
// at once; on a heading the current space stays and Enter folds it.
func (a *App) cycleSidebarStop(dir int) {
	stops := a.sidebarStops()
	if len(stops) == 0 {
		return
	}
	stop := a.nextSidebarStop(stops, dir)
	a.dirty = true
	a.headingNavSeq++
	if stop.section != "" {
		a.sidebarHeadingFocus = stop.section
		if _, panel := panelFocusKey(stop.section); !panel {
			a.revealSidebarHeading(stop.section)
		}
		return
	}
	a.sidebarHeadingFocus = ""
	_ = a.exec(model.CmdSelectWorkspace{Index: stop.workspace})
}

// nextSidebarStop is the stop one press of next_workspace (dir 1) or
// previous_workspace (dir -1) moves to from the current one.
func (a *App) nextSidebarStop(stops []sidebarStop, dir int) sidebarStop {
	at := -1
	for i, stop := range stops {
		if a.sidebarHeadingFocus != "" && stop.section == a.sidebarHeadingFocus || a.sidebarHeadingFocus == "" && stop.section == "" && stop.workspace == a.st.Active {
			at = i
			break
		}
	}
	if at < 0 && dir < 0 {
		at = 0
	}
	return stops[(at+dir+len(stops))%len(stops)]
}

// commandHints are the ⌘ keys to draw in place while ⌘ is held: ⌘1…⌘9 on
// the spaces those keys jump to, and the next / previous keys on the stop
// they move to. Nothing when no such key is a ⌘ key, or the sidebar is not
// shown wide enough to hold them.
func (a *App) commandHints() *render.CommandHints {
	if !a.commandHeld || a.st.Mobile() || a.keysTaken() {
		return nil
	}
	keys := a.sidebarConfig.CommandHintKeys()
	if !keys.Any() {
		return nil
	}
	// With the left sidebar closed or narrow only the right sidebar's plugin
	// headings can carry a hint.
	left := a.st.SidebarVisible && a.st.SidebarArea().W >= model.SidebarMinDefault
	hints := &render.CommandHints{Workspaces: map[int]string{}, Sections: map[model.Section]string{}, Panels: map[string]string{}}
	for i, ws := range a.visibleWorkspaceOrder() {
		if !left || i >= len(keys.Digits) {
			break
		}
		render.AddCommandHint(hints.Workspaces, ws, config.JoinHints(keys.Digits[i], nil))
	}
	if stops := a.sidebarStops(); len(stops) > 0 {
		for _, move := range []struct {
			dir   int
			label string
		}{{1, config.JoinHints(keys.Next, nil)}, {-1, config.JoinHints(keys.Previous, nil)}} {
			if move.label == "" {
				continue
			}
			stop := a.nextSidebarStop(stops, move.dir)
			if key, panel := panelFocusKey(stop.section); panel {
				render.AddCommandHint(hints.Panels, key, move.label)
			} else if !left {
				continue
			} else if stop.section != "" {
				render.AddCommandHint(hints.Sections, stop.section, move.label)
			} else {
				render.AddCommandHint(hints.Workspaces, stop.workspace, move.label)
			}
		}
	}
	return hints
}

// keysTaken reports something that takes the keys now (a waiting prefix,
// a dialog, a menu, COPY, RESIZE, NAVIGATE, ...): the ⌘ keys do something
// else then, so no hint is drawn.
func (a *App) keysTaken() bool {
	return a.prefix || a.dialog != nil || a.menu != nil || a.help != nil || a.navigator != nil || a.settings != nil ||
		a.cm != nil || a.resizeMode || a.workspaceNavigate
}

// commandHintsTTL ends a hold whose end never arrives (a lost message, a
// display that went away).
const commandHintsTTL = 15 * time.Second

// commandKeyEvent takes Ikesu.app's request (⌘ alone held a moment, and its
// end): while it lasts the sidebar shows the ⌘ keys in place. Any other key,
// a mouse event, paste or the window losing focus ends it. A physical ⌘ key
// (which a pane asking for every key makes the terminal report) is not the
// request and changes nothing.
func (a *App) commandKeyEvent(ev input.Event) bool {
	if held, ok := input.CommandHintsRequest(ev); ok {
		a.setCommandHeld(held, time.Now())
		return true
	}
	switch ev.Kind {
	case input.KindKey, input.KindPaste, input.KindBlur, input.KindMouseClick, input.KindMouseRelease, input.KindMouseWheel, input.KindMouseMotion:
		if ev.Key.Code == uv.KeyLeftSuper || ev.Key.Code == uv.KeyRightSuper {
			return false
		}
		a.setCommandHeld(false, time.Now())
	case input.KindFocus, input.KindUnknown, input.KindTerminalReport, input.KindKeyRelease:
	}
	return false
}

func (a *App) setCommandHeld(held bool, now time.Time) {
	if held {
		a.commandHeldAt = now
	}
	if a.commandHeld != held {
		a.commandHeld = held
		a.dirty = true
	}
}

// expireCommandHints ends a hold older than commandHintsTTL.
func (a *App) expireCommandHints(now time.Time) {
	if a.commandHeld && now.Sub(a.commandHeldAt) > commandHintsTTL {
		a.setCommandHeld(false, now)
	}
}

// sidebarCycleKey reports whether k is bound to next_workspace or
// previous_workspace (prefix: the key after the prefix).
func (a *App) sidebarCycleKey(k uv.Key, prefix bool) bool {
	for _, name := range []string{"next_workspace", "previous_workspace"} {
		for _, spec := range a.sidebarConfig.ActionBindings(name) {
			if chord, err := config.ParseChord(spec); err == nil && chord.Match(k, prefix) {
				return true
			}
		}
	}
	return false
}

func (a *App) leaveSidebarHeading() {
	if a.sidebarHeadingFocus != "" {
		a.sidebarHeadingFocus = ""
		a.dirty = true
	}
}

// headingFocusKey handles a key while ⌘J/⌘K rests on a section heading:
// Enter folds or opens it, + makes a space in it and Esc leaves it. Any other key leaves it and is
// handled as usual. COPY, RESIZE and NAVIGATE keep their own Enter and Esc.
func (a *App) headingFocusKey(k uv.Key) bool {
	if a.viewKeyAction != nil && (a.viewKeyAction.name == "next_workspace" || a.viewKeyAction.name == "previous_workspace") {
		return false
	}
	if a.sidebarCycleKey(k, false) || k.Code >= uv.KeyLeftShift && k.Code <= uv.KeyIsoLevel5Shift {
		// A modifier alone (a pane asking for every key) does not leave the
		// heading: ⌘ of the next ⌘J comes first.
		return false
	}
	modal := a.cm != nil || a.resizeMode || a.workspaceNavigate
	if a.prefixMatches(k) && !modal {
		// next_workspace may be a prefix binding; the key after it decides.
		return false
	}
	section := a.sidebarHeadingFocus
	a.dirty = true
	code := typedRune(k)
	if key, panel := panelFocusKey(section); panel {
		// A plugin heading: Enter folds it and Esc leaves it.
		if k.Mod&^uv.ModShift == 0 && !modal && (code == uv.KeyEnter || code == uv.KeyEscape) {
			a.takeHeadingKey(k.Code)
			if code == uv.KeyEscape || !slices.Contains(a.sidebarStops(), sidebarStop{section: section, workspace: -1}) {
				// Esc, or the heading went away; do not fold what is no longer drawn.
				a.sidebarHeadingFocus = ""
				return true
			}
			a.togglePanelSection(key)
			return true
		}
		a.sidebarHeadingFocus = ""
		return false
	}
	if code == '+' && a.explicitlyBound(k) {
		// The user's own binding on + keeps it.
		a.sidebarHeadingFocus = ""
		return false
	}
	if k.Mod&^uv.ModShift == 0 && !modal {
		switch code {
		case '+':
			// The heading's [new]: a space in this section, while it is there.
			a.sidebarHeadingFocus = ""
			a.takeHeadingKey(k.Code)
			if slices.Contains(a.sidebarStops(), sidebarStop{section: section, workspace: -1}) {
				a.newWorkspaceInSection(section)
			}
			return true
		case uv.KeyEnter:
			a.takeHeadingKey(k.Code)
			if !slices.Contains(a.sidebarStops(), sidebarStop{section: section, workspace: -1}) {
				// The heading went away; do not fold what is no longer drawn.
				a.sidebarHeadingFocus = ""
				return true
			}
			a.toggleSection(section)
			// Folding resets the list scroll; keep the heading in view.
			a.revealSidebarHeading(section)
			return true
		case uv.KeyEscape:
			a.sidebarHeadingFocus = ""
			a.takeHeadingKey(k.Code)
			return true
		}
	}
	a.sidebarHeadingFocus = ""
	return false
}

func (a *App) takeHeadingKey(code rune) {
	a.headingNavSeq++
	if a.headingReleases == nil {
		a.headingReleases = map[rune]bool{}
	}
	a.headingReleases[code] = true
}

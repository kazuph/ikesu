package api

const MethodClientViewList = "client.view.list"

// ClientView describes a terminal's last painted workspace, never session focus.
// PaneIDs contains only displayed panes in the selected tab, excluding covered panes.
// WorkspacePaneIDs contains every pane of the displayed workspace, in every tab,
// including covered panes, so a decision of that space can be held while the
// user is in the space (moving to a neighbouring pane, tab, or popup).
// Focused is nil until the terminal explicitly reports focus or blur.
type ClientView struct {
	ClientID    int      `json:"client_id"`
	MachineID   string   `json:"machine_id"`
	Session     string   `json:"session"`
	WorkspaceID string   `json:"workspace_id"`
	PaneIDs     []string `json:"pane_ids"`
	// WorkspacePaneIDs is nil from clients older than 0.4.147.
	WorkspacePaneIDs []string `json:"workspace_pane_ids,omitempty"`
	Focused          *bool    `json:"focused"`
	// FocusedPaneID is the pane that takes the keys ("p3"), where a command
	// approval opens its own view. Empty from clients older than 0.4.334.
	FocusedPaneID string `json:"focused_pane_id,omitempty"`
	// DesktopApp is the IKESU_DESKTOP_APP_INSTANCE that Ikesu.app gave the
	// terminal it runs: the app finds its own terminal by it even after the
	// terminal reconnects with another client_id (an upgrade, a handoff).
	// Empty for other terminals and clients older than 0.4.343.
	DesktopApp string `json:"desktop_app,omitempty"`
}
type ClientViewListResult struct {
	Type  string       `json:"type"`
	Views []ClientView `json:"views"`
}

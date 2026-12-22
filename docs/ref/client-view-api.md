# Display state API

`client.view.list` → `{type:"client_view_list",views:[{client_id,machine_id,session,workspace_id,pane_ids,workspace_pane_ids,focused,focused_pane_id?,desktop_app?}]}`. `events.subscribe` accepts `client.view_changed` (wire event `client_view_changed`) for updates and disconnects.

Each view comes from that terminal's last painted snapshot of its displayed workspace:

- `pane_ids`: the panes actually painted in the selected tab. A pane any part of which is covered by a menu, dialog, help, settings, navigator or a visible popup is left out; a visible popup pane is included. In fullscreen copy mode the copied pane replaces the tab's panes.
- `workspace_pane_ids`: every pane of the displayed workspace in every tab, including covered panes, plus a visible popup or overlay pane. Clients older than 0.4.147 omit the field; readers fall back to `pane_ids`.
- Both lists are `p<N>` ids sorted as strings.

`desktop_app` is the `IKESU_DESKTOP_APP_INSTANCE` value Ikesu.app gives the terminal it runs, so the app finds its own terminal after the terminal reconnects with a new `client_id`; omitted for other terminals. `focused` is null until a terminal focus/blur report, then boolean. A disconnected terminal is removed. No shared workspace focus or persisted state is used. Unreported clients are omitted. Machine IDs match the local saved catalog (`local` for the local machine). Empty session/workspace/panes means the display cannot currently be identified.

# Command Palette

Command Palette lets a user search across threads, issues, pull requests, settings, and navigation routes, run global actions in `>` mode, and jump directly to the chosen destination.

## Sub-features

- `cmdk-open` opens the palette from the top bar button, sidebar search button, `Cmd+K`, and `Cmd+Shift+P`.
- `cmdk-search` filters navigation and settings entries as the user types.
- `cmdk-actions` switches to action-only mode when prefixed with `>` or opened via `Cmd+Shift+P`.
- `cmdk-navigate` executes the chosen item, closes the palette, and switches to the target view.
- `cmdk-dismiss` closes the palette cleanly on `Escape` without changing the active route.

## How to get to it (user POV)

- Click the `Jump to…` (`Command Palette`) button in the top bar.
- Click the magnifying glass (`Search (⌘K)`) button in the left sidebar header.
- Press `Cmd+K` anywhere in the window for search mode.
- Press `Cmd+Shift+P` anywhere in the window for `>` actions mode.

## Driving it with control-nova

Preconditions:

- Isolated Glitched Nova GUI and daemon are running (`"$CONTROL" doctor` reports `"ok": true`).
- Window is on the baseline Home screen (`What should we build?`).

- **Top bar entry.** Open the palette from the top bar. Run `"$CONTROL" ui press key=topbar-cmdk --settle`. A dialog appears with focused `textField` `key=cmdk-input` and `scroll` `key=cmdk-results`.
- **Dismiss with Escape.** Close the palette without navigating. Run `"$CONTROL" ui key Escape --settle`. The `cmdk-input` field disappears and Home remains active.
- **Sidebar search entry.** Open from the sidebar button. Run `"$CONTROL" ui press key=sb-search-btn --settle`. `key=cmdk-input` reappears with focus.
- **Filter results.** Search for Drive Memory. Run `"$CONTROL" ui fill key=cmdk-input "Drive Memory" --settle`. The results list narrows to show `key=cmdk-row-nav-drive-memory` ("Drive · Memory").
- **Action mode (`>`).** Switch to actions-only mode. Run `"$CONTROL" ui fill key=cmdk-input ">Add Project" --settle`. `key=cmdk-row-act-add-project` ("Add Project") is visible while non-action navigation entries are excluded.
- **Execute navigation.** Clear and select Issues. Run `"$CONTROL" ui fill key=cmdk-input "Issues" --settle` and `"$CONTROL" ui press key=cmdk-row-nav-issues --settle`. The palette closes and the Issues toolbar (`key=issues-new-btn`) appears.
- **Keyboard shortcut entry.** Reopen via keyboard. Run `"$CONTROL" ui key CmdOrCtrl+K --settle`. `key=cmdk-input` opens with focus; press `Escape` via `"$CONTROL" ui key Escape --settle` to close.
- **Proof.** Capture the filtered palette state and resulting route. Run `"$CONTROL" ui press key=topbar-cmdk --settle`, `"$CONTROL" ui fill key=cmdk-input "Issues" --settle`, `"$CONTROL" ui snapshot -i > "$EVIDENCE_DIR/cmdk-filtered.snapshot.txt"`, `"$CONTROL" ui screenshot "$EVIDENCE_DIR/cmdk-filtered.png"`, and `"$CONTROL" ui press key=cmdk-row-nav-issues --settle`, then `"$CONTROL" ui screenshot "$EVIDENCE_DIR/cmdk-issues.png"`.

## Gotchas

- `cmdk-results` renders many items marked `offscreen` inside its scroll container. Filter the query in `key=cmdk-input` before pressing a row so the target item is visible and unambiguous.
- Pressing `CmdOrCtrl+Shift+P` opens the palette with `>` prefilled in `cmdk-input`; verify `value=">"` rather than assuming an empty search box.
- Pressing `Escape` while a modal opened from the palette (such as Add Project) is open closes that modal, not a previously closed palette.

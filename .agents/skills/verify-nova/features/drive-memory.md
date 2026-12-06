# Drive & Memory

Drive & Memory lets a user create, inspect, edit, live-preview, save, forget, and restore local agent memory topics persisted as YAML-frontmatter Markdown files under `<data-dir>/memory/`.

## Sub-features

- `memory-open` navigates to Drive and switches to the Memory tab.
- `memory-create-edit` creates a new topic, edits its title, description, and Markdown body, and updates Live Preview.
- `memory-save-disk` saves the topic through `novad` and writes a real Markdown file under `<data-dir>/memory/user/`.
- `memory-forget-restore` soft-forgets a topic, reveals it via `Show forgotten`, and restores it with `Undo / Restore`.

## How to get to it (user POV)

- Click `Drive` (`key=topnav-drive`) in the left sidebar navigation list, then click the `Memory` tab (`key=drv-tab-memory`).
- Open Command Palette (`Cmd+K`) and select `Drive · Memory` (`key=cmdk-row-nav-drive-memory`).
- Open deep link `nova://memory`.

## Driving it with control-nova

Preconditions:

- Isolated Glitched Nova GUI and daemon are running (`"$CONTROL" doctor` reports `"ok": true`).
- `<data-dir>/memory/` contains no topic named `Deployment rules`.

- **Open Drive -> Memory.** Navigate to Drive and select the Memory tab. Run:
  `"$CONTROL" ui press key=topnav-drive --settle`
  `"$CONTROL" ui press key=drv-tab-memory --settle`
  The Memory toolbar appears with `key=mem-new-btn`, scope chips (`key=mem-scope-all`, `key=mem-scope-user`), `key=mem-search`, and `key=mem-show-forgotten`.
- **Create a topic.** Click `New Topic`. Run `"$CONTROL" ui press key=mem-new-btn --settle`. A new item (`Untitled Memory Topic`) appears in the list, the tab label updates to `Memory (1)`, and editor fields `key=mem-ed-title`, `key=mem-ed-desc`, and `key=mem-ed-body` appear.
- **Edit and verify Live Preview.** Update title, description, and body:
  `"$CONTROL" ui fill key=mem-ed-title "Deployment rules" --settle`
  `"$CONTROL" ui fill key=mem-ed-desc "Production release checklist" --settle`
  `"$CONTROL" ui fill key=mem-ed-body "## Release Gate\n\n- Run race tests before tagging.\n" --settle`
  Live Preview updates to show heading `Release Gate` and list item `Run race tests before tagging.`.
- **Save to daemon and disk.** Click `Save`. Run `"$CONTROL" ui press key=mem-save-btn --settle`. Wait for the file to appear on disk under `/tmp/$NOVA_VERIFY_RUN_ID/data/memory/` and verify its contents:
  `ls -la "/tmp/$NOVA_VERIFY_RUN_ID/data/memory/user"`
  `cat "/tmp/$NOVA_VERIFY_RUN_ID/data/memory/user/"*.md > "$EVIDENCE_DIR/memory-topic.md"`
  The saved Markdown file contains frontmatter `title: Deployment rules` and body `Run race tests before tagging.`.
- **Independent second view via MCP.** Confirm `novad` returns the saved topic over MCP:
  `"$CONTROL" mcp memory_list '{}' > "$EVIDENCE_DIR/memory-mcp.json"`
  The JSON response includes `Deployment rules`.
- **Forget and restore.** Soft-forget the topic, toggle `Show forgotten`, and restore it:
  `"$CONTROL" ui press key=mem-forget-btn --settle`
  `"$CONTROL" ui press key=mem-show-forgotten --settle`
  `"$CONTROL" ui wait --text "Forgotten" --timeout 5000`
  `"$CONTROL" ui press key=mem-restore-btn --settle`
  `"$CONTROL" ui wait key=mem-forget-btn --timeout 5000`
  The topic returns to active state and `key=mem-forget-btn` reappears.
- **Proof.** Capture the edited, saved, and restored editor state:
  `"$CONTROL" ui snapshot -i > "$EVIDENCE_DIR/memory-saved.snapshot.txt"`
  `"$CONTROL" ui screenshot "$EVIDENCE_DIR/memory-saved.png"`

## Gotchas

- Clicking `New Topic` creates an in-memory draft locally; no file is written to `<data-dir>/memory/` until `key=mem-save-btn` is pressed.
- Forgetting a topic hides it from the list when `Show forgotten` (`key=mem-show-forgotten`) is unchecked. Toggle `key=mem-show-forgotten` before verifying the `Forgotten` badge or pressing `key=mem-restore-btn`.
- Always check the actual Markdown file under `/tmp/$NOVA_VERIFY_RUN_ID/data/memory/` and `control-nova mcp memory_list '{}'`; the toast `"Memory saved"` appears optimistically before the RPC finishes.

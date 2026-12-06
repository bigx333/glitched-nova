# Issues Tracker

Issues Tracker lets a user create local issues, inspect them in List or Kanban Board views, filter by search text, post comments in the detail panel, and rely on durable SQLite persistence across views and MCP queries.

## Sub-features

- `issues-create` creates a new issue through the New Issue modal with title, Markdown description, and assignee.
- `issues-list-and-board` renders the created issue in both List and Kanban Board views.
- `issues-detail-comment` opens the slide-in detail panel and persists a Markdown comment.
- `issues-search` filters visible issues by title, code, or assignee.
- `issues-persist` confirms the issue and comment are stored in `nova.sqlite` and returned by `nova mcp`.

## How to get to it (user POV)

- Click `Issues` (`key=topnav-issues`) in the left sidebar navigation list.
- Open Command Palette (`Cmd+K`) and choose `Issues` (`key=cmdk-row-nav-issues`).
- Open deep link `nova://issues` or `nova://issue/<id>`.

## Driving it with control-nova

Preconditions:

- Isolated Glitched Nova GUI and daemon are running (`"$CONTROL" doctor` reports `"ok": true`).
- The disposable database contains no issue titled `Verify parser crash`.

- **Open Issues page.** Navigate from the sidebar. Run `"$CONTROL" ui press key=topnav-issues --settle`. The Issues toolbar appears with `key=issues-new-btn`, `key=issues-search`, and `key=issues-view-mode` (`List` checked).
- **Open New Issue modal.** Click `New Issue`. Run `"$CONTROL" ui press key=issues-new-btn --settle`. A dialog opens with focused `key=new-iss-title`, `key=new-iss-desc`, `key=new-iss-assignee`, and `key=new-iss-submit`.
- **Fill and submit issue.** Enter issue fields and submit. Run:
  `"$CONTROL" ui fill key=new-iss-title "Verify parser crash" --settle`
  `"$CONTROL" ui fill key=new-iss-desc "Reproduced with empty payload." --settle`
  `"$CONTROL" ui fill key=new-iss-assignee "qa-bot" --settle`
  `"$CONTROL" ui press key=new-iss-submit --settle`
  `"$CONTROL" ui wait key=new-iss-title --gone --timeout 5000`
  `"$CONTROL" ui wait --text "Verify parser crash" --timeout 5000`
  The modal closes (`new-iss-title` disappears) and the new issue row appears in List view with a generated code (for example `CAP-1`).
- **Switch to Board view.** Toggle to Kanban Board. Run `"$CONTROL" ui snapshot -i` to get the ref for `[radio] "Board" segment` (or press it directly) and run `"$CONTROL" ui press <board-ref> --settle`. The issue card appears inside the `Todo` column.
- **Open detail panel and add comment.** Switch back to List view (or press the issue card `key=kanban-card-<id>` / list row `key=iss-row-<id>`), wait for `key=iss-cm-draft`, then post a comment:
  `"$CONTROL" ui fill key=iss-cm-draft "Confirmed root cause in tokenizer." --settle`
  `"$CONTROL" ui press key=iss-cm-post --settle`
  `"$CONTROL" ui wait --text "Confirmed root cause in tokenizer." --timeout 5000`
  The comment renders in the detail panel and `key=iss-cm-draft` clears.
- **Verify search filter.** Close the detail panel (`"$CONTROL" ui press key=iss-det-close --settle`), switch back to `List` view (press `[radio] "List"` ref from `snapshot -i`), search for a non-matching term (`"$CONTROL" ui fill key=issues-search "no-such-issue" --settle`), confirm `No issues found` appears (`wait --text "No issues found"`), then clear (`"$CONTROL" ui fill key=issues-search "" --settle`) and confirm `Verify parser crash` returns.
- **Verify side effects (independent second view).** Confirm persistence via both MCP and read-only SQLite:
  `"$CONTROL" mcp issue_list '{}' > "$EVIDENCE_DIR/issues-mcp.json"`
  `"$CONTROL" sql "SELECT id, code, title, assignee FROM issues" > "$EVIDENCE_DIR/issues-sql.json"`
  `"$CONTROL" sql "SELECT issue_id, author, body FROM issue_comments" > "$EVIDENCE_DIR/issue-comments-sql.json"`
  Both outputs contain `Verify parser crash`, `qa-bot`, and `Confirmed root cause in tokenizer.`.
- **Proof.** Save snapshot and screenshot of the issue and detail panel before cleanup:
  `"$CONTROL" ui snapshot -i > "$EVIDENCE_DIR/issues-detail.snapshot.txt"`
  `"$CONTROL" ui screenshot "$EVIDENCE_DIR/issues-detail.png"`

## Gotchas

- Issue IDs are daemon-generated UUIDs, so `key=iss-row-<id>` and `key=kanban-card-<id>` include the runtime ID. Read the row's key or `@eN` ref from `snapshot -i` (or from `control-nova sql`) after creation.
- `List` and `Board` are segmented radios inside `key=issues-view-mode` without individual element keys; press them by their `@eN` ref from `snapshot -i`.
- Clicking `Create Issue` dispatches an async RPC to `novad`. Always `wait key=new-iss-title --gone` first before `wait --text "<title>"`, because `wait --text` also matches the open modal's text field value.
- Before initial daemon hydration completes, the New Issue modal shows `State: Default` and sends an empty `stateId` so `novad` assigns its seeded default state (`state_todo`).
- Leaving a non-empty query in `key=issues-search` hides newly created issues until cleared.
- Empty search states differ by view mode: `List` view displays `"No issues found"`, whereas `Board` view keeps its columns and displays `"Drop issues here"` inside empty columns.

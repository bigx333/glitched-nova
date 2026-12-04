# Projects & Settings

Projects & Settings lets a user register a local Git repository as a Nova project through the Add Project modal or Settings -> Projects & setup, inspect and configure it in Settings, and select it from the Home thread composer.

## Sub-features

- `project-add-modal` registers a local Git repository folder via the frosted Add Project modal (`Folder` tab).
- `project-settings-view` displays the registered project under `Settings -> Projects & setup` with its path and controls.
- `project-home-picker` exposes the registered project in Home's `Project` menu button (`key=home-project-select`).
- `project-persist` confirms the project row exists in `nova.sqlite`.

## How to get to it (user POV)

- Open Command Palette (`Cmd+K`) and choose `Add Project` (`key=cmdk-row-act-add-project`).
- Click `Settings (⌘,)` (`key=sb-settings-btn`) or press `Cmd+,`, then select `Projects & setup` (`key=ssec-projects`).
- Click the `Project` menu button (`key=home-project-select`) below the Home composer and choose `+ Add project…`.

## Driving it with control-nova

Preconditions:

- Isolated Glitched Nova GUI and daemon are running (`"$CONTROL" doctor` reports `"ok": true`).
- A disposable local Git repository fixture exists:
  `REPO_PATH="$("$CONTROL" seed-repo verify-sample)"`

- **Open Add Project modal.** Open Command Palette and launch Add Project. Run:
  `"$CONTROL" ui press key=topbar-cmdk --settle`
  `"$CONTROL" ui press key=cmdk-row-act-add-project --settle`
  The Add Project dialog opens on the `Folder` tab with `key=add-proj-folder-path`, `key=add-proj-folder-name`, and `key=add-proj-folder-submit` (initially `disabled`).
- **Fill repository path and name.** Enter the disposable Git repo path and display name:
  `"$CONTROL" ui fill key=add-proj-folder-path "$REPO_PATH" --settle`
  `"$CONTROL" ui fill key=add-proj-folder-name "Verify Sample" --settle`
  Wait for directory inspection to finish so `key=add-proj-folder-submit` becomes enabled (check with `"$CONTROL" ui snapshot -i | grep add-proj-folder-submit`).
- **Submit project.** Click `Confirm Add Project`. Run:
  `"$CONTROL" ui press key=add-proj-folder-submit --settle`
  `"$CONTROL" ui wait key=add-proj-folder-path --gone --timeout 8000`
  The modal closes.
- **Verify in Settings -> Projects & setup.** Open Settings and switch to Projects:
  `"$CONTROL" ui press key=sb-settings-btn --settle`
  `"$CONTROL" ui press key=ssec-projects --settle`
  `"$CONTROL" ui wait --text "Verify Sample" --timeout 5000`
  `Verify Sample` is listed with its path `$REPO_PATH`.
- **Verify in Home composer.** Return to Home and inspect the project selector:
  `"$CONTROL" ui press key=sb-brand --settle`
  `"$CONTROL" ui wait --text "Verify Sample" --timeout 5000`
  `key=home-project-select` updates from `"Project: No project (Scratch)"` to include `Verify Sample`.
- **Verify side effects in SQLite.** Query the persisted projects table:
  `"$CONTROL" sql "SELECT id, name, root_path, default_branch FROM projects" > "$EVIDENCE_DIR/projects-sql.json"`
  The JSON output contains `Verify Sample`, `$REPO_PATH`, and `main`.
- **Proof.** Capture Settings and Home proof artifacts:
  `"$CONTROL" ui snapshot -i > "$EVIDENCE_DIR/projects-home.snapshot.txt"`
  `"$CONTROL" ui screenshot "$EVIDENCE_DIR/projects-home.png"`

## Gotchas

- Never click `Choose Folder…` (`key=add-proj-choose-folder`) during automated verification: it opens a native macOS `NSOpenPanel` modal that `mygo-automation` cannot control. Always fill `key=add-proj-folder-path` directly.
- Folder path inspection runs asynchronously with a short debounce after filling `key=add-proj-folder-path`. Wait until `key=add-proj-folder-submit` is no longer `disabled` before pressing it.
- Always use `"$CONTROL" seed-repo` instead of pointing at a real repository in `~/Projects` so verification worktrees or setup scripts never touch real checkouts.
- On macOS, `/tmp` symlinks to `/private/tmp`; `nova.sqlite` stores the normalized real path (`/private/tmp/...`).

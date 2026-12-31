# Check of the standard behavior

Tries rows of `docs/standard-behavior.md` in the running app, with real key presses and clicks, and prints `ok` or `NO` for each. A `NO` means that the app does something else than the row says.

The groups share one screen, so run them one after the other.

Needs Linux with an X display, `xdotool`, `wmctrl`, `xclip`, `sqlite3`, `dbus-send`, ImageMagick, and Python with `dbus` and `gi`. Don't use the mouse or keyboard while it runs.

```bash
go build -tags e2e -o /tmp/nvb/nova ./cmd/nova
go build -o /tmp/nvb/mygo-automation github.com/egoist/mygo/plugins/automation/cmd/mygo-automation
scripts/standard-check/phone/build.sh /tmp/nvb/phone

export RUN=~/stdcheck NOVA=/tmp/nvb/nova AUTOMATION=/tmp/nvb/mygo-automation
scripts/standard-check/check.py chat scroll      # about 75 s
scripts/standard-check/check.py turn turnagain   # about 75 s: one turn from start to end (CHAT-09, 10, 12, 13, 17, 27)
scripts/standard-check/check.py composer queue   # about 60 s
scripts/standard-check/check.py cards restart    # about 50 s
scripts/standard-check/check.py list new set     # about 90 s
scripts/standard-check/check.py diff back        # about 260 s
scripts/standard-check/check.py conn             # about 75 s
scripts/standard-check/check.py more             # about 85 s
python3 -c 'import sys; sys.path.insert(0, "scripts/standard-check"); import app; app.stop()'
PHONE=1 scripts/standard-check/check.py          # about 240 s, after the groups chat and turn: phone, turn, turnagain, phonemore and phoneconn
```

- `RUN` holds all data: the app's folder, a small repository, `agent.log` with everything the agent got, and `shots/`. Use a new folder for a clean start.
- `bin/claude` is a scripted stand-in for the Claude Code CLI. The words `sc:NAME` in a message choose what it does, for example `sc:limit` for a usage limit. The list is at its end. No model is asked.
- `bin/gh` is a stand-in for GitHub's CLI. It answers with the pull request in `$RUN/pr.json`. The repository's remote is made up and can't be reached.
- `notifier.py` stands in for the system's notification service, on a D-Bus of its own.
- `app.Wire` is a line to a hub that a script can cut and mend.
- With `REAL=1` and another `RUN`, `app.py` starts the app with the real `claude`, for trying things by hand.
- `phone/` builds the phone's interface for a desktop window. It changes no file of the app.
- Rows that no script can judge are named with their picture. The other rows of the table were checked by hand.

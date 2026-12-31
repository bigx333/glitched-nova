#!/usr/bin/env python3
"""Checks rows of docs/standard-behavior.md in the running app.

    check.py chat|scroll|composer|queue|cards|restart|more|list|new|diff|back|conn|set ...   (all without names)

Prints "ROW ok|NO what was seen". A NO is a difference from the row, not a
fault of the run. Rows that need an eye are named with their picture in
$RUN/shots. See README.md.
"""
import sys, traceback
from app import *

SEEN = []


def row_(name, ok, seen=""):
    SEEN.append((name, bool(ok)))
    print(f"{name} {'ok' if ok else 'NO'} {str(seen)[:170]}", flush=True)


def y(pattern):
    b = bounds(pattern)
    return b and round(b[1])


def running():
    return "Stop" in btn()


def wait_end(limit=40):
    for _ in range(limit * 2):
        if not running():
            return
        time.sleep(0.5)


def chat_rows():
    new("sc:order check", 1.0)
    s = snap()
    row_("CHAT-08", "Thinking…" in s, "a status line before the first text")
    for n in ("fail", "err", "edit", "code", "tools", "compact", "todo"):
        new(f"sc:{n} check", 0.5)
    open_thread("sc:todo check")
    s = snap()
    row_("CHAT-19", re.search(r"\d/5", s), "the agent's own to-do list with a count")
    open_thread("sc:order check")
    row_("CHAT-20", "No todos tracked" not in snap(), "no to-do panel without items")
    open_thread("sc:compact check"); wait_end(12); time.sleep(0.5)
    row_("CHAT-23", re.search("[Cc]ompacted|compaction (done|is)", " ".join(t for t in texts() if "Before" not in t and "After" not in t)), texts())
    open_thread("sc:tools check"); wait_end(12)
    press(find(r"cluster-\S+-hdr")); time.sleep(0.4)
    t = texts()
    row_("CHAT-14", not any(x.startswith("mcp__") or x.startswith("{") for x in t), [x for x in t if x.startswith(("mcp__", "{"))])
    shot("chat-tools")
    open_thread("sc:err check")
    row_("CHAT-26", "API Error: 500" in snap(), "the reason of the failure")
    open_thread("sc:edit check")
    press(find("Open diff")); time.sleep(1)
    row_("CHAT-18", "TWO changed" in snap() or "notes.txt" in snap(), "picture chat-diff"); shot("chat-diff")
    open_thread("sc:code check")
    hit('"Copy code"'); time.sleep(0.2)
    row_("CHAT-32", "items.reduce" in clip() and "```" not in clip(), "code in the clipboard")
    press(find("amsg-copy")); time.sleep(0.3)
    row_("CHAT-33", "Look at" in clip() and "That is the fix" in clip(), "the whole reply in the clipboard")
    hit(r'\[link\] "src/app.js:150'); time.sleep(1.2)
    row_("CHAT-34", "app.js" in snap(), "picture chat-link: line 150 is marked"); shot("chat-link")
    open_thread("sc:tools check"); hit("key=chat-.*-editor"); time.sleep(0.3); key("ctrl+f"); time.sleep(0.5); typ("SyntaxError"); time.sleep(0.6); none = "No matches" in snap()
    key("ctrl+a"); typ("Cart total is wrong"); time.sleep(0.8); s = snap(); shot("chat-find"); key("Escape"); time.sleep(0.5)
    row_("CHAT-35", none and "1 of 1" in s and "Previous match" not in snap(), f"finds text in a folded tool call: {'1 of 1' in s}; nothing where there is none: {none}; Escape closes it")


def scroll_rows():
    new("sc:slow n=16 check", 2.5)
    a = [f"/tmp/stdfl{i}.png" for i in range(5)]
    for f in a:
        sh("import", "-window", win(), "-crop", "600x60+266+215", "+repage", f); time.sleep(0.15)
    d = [subprocess.run(["compare", "-metric", "AE", p, q, "null:"], capture_output=True, text=True).stderr for p, q in zip(a, a[1:])]
    row_("CHAT-31", set(d) == {"0"}, f"changed pixels in finished text: {d}")
    time.sleep(5)
    row_("CHAT-03", any(l for l in snap("--full").splitlines() if "This is paragraph" in l and "offscreen" not in l and "[text]" in l) and not find("scroll-end-pill"), "still at the end")
    wheel(-8); time.sleep(0.6)
    row_("CHAT-05", find("scroll-end-pill"), "a button to the end")
    line = [l for l in snap("--full").splitlines() if '[text] "This is paragraph' in l and "offscreen" not in l][2]
    words = re.escape(re.search(r'"(This is paragraph \d+ of)', line)[1])
    ident = rf" id={re.search(r'id=(\d+)', line)[1]}$"
    ys = [y(ident)]
    for _ in range(4):
        time.sleep(1); ys.append(y(ident))
    wait_end(); time.sleep(0.5); ys.append(y(ident))
    row_("CHAT-04", len(set(ys)) == 1, f"y of the paragraph being read: {ys}")
    new("sc:x other", 1.2)
    open_thread("sc:slow n=16 check")
    back = y(rf'\[text\] "{words}')  # the element is a new one
    row_("CHAT-02", back and abs(back - ys[0]) < 3, f"y before {ys[0]}, after coming back {back}")
    if find("scroll-end-pill"):
        press(find("scroll-end-pill")); time.sleep(0.6)
    row_("CHAT-01", y(r'\[text\] "End of the long reply') is not None, "the end of the chat")
    put("sc:slow n=8 second"); key("Return"); time.sleep(0.5)
    ys = []
    for _ in range(6):
        ys.append(y(r'\[text\] "sc:slow n=8 second')); time.sleep(0.4)
    row_("CHAT-07", ys[0] and ys[0] < 260 and len(set(ys[1:])) == 1, f"y of the own message as the reply grows: {ys}")


def composer_rows():
    new("sc:x composer", 1.5)
    typ("abc"); time.sleep(0.3)
    row_("COMP-01", "abc" in field(), f"typed after sending from the start page: {field()!r}")
    put(""); row_("COMP-06", any("disabled" in b for b in btn()), btn())
    put("one"); key("shift+Return"); typ("two"); time.sleep(0.3)
    row_("COMP-05", "\\n" in field(), field())
    put("a draft"); new("sc:x second", 1.2)
    row_("COMP-03 (other chat)", "a draft" not in field(), field())
    open_thread("sc:x composer")
    row_("COMP-03 (draft)", "a draft" in field(), f"draft after coming back: {field()!r}")
    put(""); key("Up"); time.sleep(0.4)
    row_("COMP-22", "sc:x composer" in field(), f"after Up: {field()!r}")
    n = len(got()); put("/pla"); time.sleep(0.5); key("Return"); time.sleep(1.2)
    row_("COMP-20", len(got()) == n, "Enter in the / list picks; sent to the agent: " + str([m["message"]["content"][0]["text"] for m in got()[n:]]))
    n = len(got()); put("look at @cart"); time.sleep(0.8); key("Return"); time.sleep(1.2)
    row_("COMP-21", len(got()) == n and "src/cart.js" in field(), "Enter in the @ list picks; sent to the agent: " + str([m["message"]["content"][0]["text"] for m in got()[n:]]))
    big = "".join(f"line {i} of a big log\n" for i in range(3000))
    subprocess.run(["xclip", "-selection", "clipboard", "-i"], input=big, text=True, env=ENV, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    put(""); key("ctrl+v"); time.sleep(1.2)
    row_("COMP-19", '"line 0 of a big log' not in snap(), "a big paste is a chip, not 3,000 lines in the field"); shot("comp-paste")
    put("keep me"); press(find("-model-picker")); time.sleep(0.4); typ("hai"); time.sleep(0.4)
    row_("COMP-24", "hai" not in field(), f"typing in the model picker went to: {field()!r}")
    key("Escape"); time.sleep(0.3); press(find("-model-picker")); time.sleep(0.4); press(find('"Haiku"')); time.sleep(0.4); effort = 'slider] "Effort"' in snap(); shot("comp-effort"); key("Escape"); time.sleep(0.4)
    row_("COMP-23", "keep me" in field() and "Model: Haiku" in snap(), "Haiku, draft kept")
    row_("COMP-25", not effort, "no effort for a model that the CLI reports without levels")


def queue_rows():
    new("sc:longtool queue", 2)
    empty = btn(); put("abc"); typed = btn(); put(""); cleared = btn()
    row_("COMP-07", empty == cleared == ["Stop"] and "Send" in typed, (empty, typed, cleared))
    put("/"); time.sleep(0.3); key("Escape"); time.sleep(0.4); menu = running() or "Send" in btn(); put(""); key("Escape"); time.sleep(1)
    row_("COMP-09", menu and not running(), "the first Escape closes the list, the second stops")
    row_("CHAT-25", chat().count('[text] "Stopped"') == 1, "one notice")
    row_("CHAT-24", "failed" not in " ".join(texts()), texts()[:4])
    new("sc:longtool pause", 2)
    for q in ("queued one", "queued two"):
        put(q); press(find('"Queue"')); time.sleep(0.4)
    s = snap()
    row_("COMP-10", "Queued follow-ups (2)" in s, "a list at the composer")
    row_("COMP-11", re.search(r'"Edit[^"]*"[^\n]*queue|queue[^\n]*edit', s, re.I), "edit beside Send now and Cancel"); shot("queue")
    n = len(got()); press(find('"Stop"')); time.sleep(2.5)
    s = snap()
    row_("COMP-14", len(got()) == n and re.search("paused", s, re.I), f"kept after Stop: {len(got()) == n}; it says: " + str(re.findall(r'"(Runs next[^"]*|[^"]*[Pp]aused[^"]*)"', s))); shot("queue-stopped")
    new("sc:slow n=3 order", 1)
    for q in ("alpha", "beta"):
        put(q); press(find('"Queue"')); time.sleep(0.3)
    time.sleep(7)
    row_("COMP-13", [m["message"]["content"][0]["text"] for m in got()][-2:] == ["alpha", "beta"], "the queue goes out in order")
    new("sc:tools steer", 2); put("steer me"); key("Return"); time.sleep(3)
    row_("COMP-15", "Steered with: steer me" in snap(), "a steer is read within the turn")


def agent_got(text, since):
    """What the agent process read about it after a place in its log."""
    return [l for l in LOG.read_text()[since:].splitlines() if text in l]


def reason_row():
    """PERM-05: the reason is typed on the card of a permission."""
    if not find("perm-allow"):
        new("sc:perm reason", 2)
    at = len(LOG.read_text()); hit("perm-reason-"); time.sleep(0.3); typ("use npm pack instead"); time.sleep(0.4); shot("card-reason")
    key("Return"); time.sleep(1.5); l = agent_got("use npm pack instead", at); shot("card-reason-after")
    row_("PERM-05", len(l) == 1 and '"deny"' in l[0] and '"allow"' not in l[0], f"what the agent read: {l[0][-230:] if l else None}")
    wait_end()


def keys_row():
    """PERM-06: Ctrl+Enter allows, Enter alone does nothing, Escape only denies."""
    new("sc:perm keys", 2.5); at = len(LOG.read_text()); key("Return"); time.sleep(0.6); inert = bool(find("perm-allow"))
    key("ctrl+Return"); time.sleep(1.5); allowed = agent_got('"behavior": "allow"', at) or agent_got('"behavior":"allow"', at)
    row_("PERM-06 (allow)", inert and allowed, f"Enter alone left the card: {inert}; Ctrl+Enter allowed: {bool(allowed)}"); wait_end()
    new("sc:perm escape", 2.5); at, n = len(LOG.read_text()), len(got()); key("Escape"); key("Escape"); time.sleep(0.7); on, card = running(), find("perm-allow"); shot("card-escape")
    denied = agent_got('"deny"', at); stopped = agent_got("interrupt", at)
    row_("PERM-06", denied and not stopped and not card, f"denied: {len(denied)}; asked the agent to stop: {len(stopped)}; still at work after it: {on}"); wait_end()
    print("   how the chat ends:", texts()[-4:])


def cards_rows():
    new("sc:perm two cards", 2)
    s = snap()
    row_("PERM-01", 'key=perm-allow' in s and "key=perm-deny" in s, "Allow and Deny")
    row_("PERM-02", "LAST-WORD-OF-THE-COMMAND" in snap("--full") or bounds("perm-cmd"), "picture card-command"); shot("card-command")
    put("my draft"); press(find("perm-allow"))
    row_("PERM-03", "Build and pack" not in snap(), "the card is gone")
    time.sleep(1.6); row_("PERM-10", field() == "my draft", field())
    reason_row()
    keys_row()
    new("sc:perm two always", 2); press(find("perm-always")); time.sleep(2.5)
    row_("PERM-04", "Allowed (2)" in " ".join(texts()), "no second card")
    new("sc:ask three cards", 2); hit("clarify-title-blk"); key("2"); time.sleep(0.3)
    row_("PERM-08", not re.search(r"Next question[^\n]*disabled", snap()), "the key 2 chooses the second option")
    key("Down"); time.sleep(0.3); shot("card-arrow"); print("   picture card-arrow: after the arrow down, Red would have to be chosen")
    press(find("clarify-opt.*-1")); press(find("clarify-step-next")); time.sleep(0.3); press(find("clarify-cyc-prev")); time.sleep(0.3)
    row_("PERM-09", not re.search(r"Next question[^\n]*disabled", snap()), "Back shows the earlier answer")
    open_thread("sc:perm keys"); open_thread("sc:ask three cards")
    row_("PERM-11", not re.search(r"Next question[^\n]*disabled", snap()), "the chosen answer after leaving the chat")
    if re.search(r"Next question[^\n]*disabled", snap()):
        press(find("clarify-opt.*-1"))
    press(find("clarify-step-next")); time.sleep(0.3)
    press(find("clarify-other-opt")); time.sleep(0.3); typ("Medium please"); press(find("clarify-step-next")); time.sleep(0.3)
    press(find('"Home" key=clarify')); press(find('"Confirm"')); time.sleep(1.5)
    row_("PERM-07", "Medium please" in LOG.read_text()[-9000:], "own answer reached the agent")
    row_("PERM-12", any("Which color" in t and "You answered" not in t for t in texts()), texts()[:4])
    new("sc:plan cards", 2.5)
    row_("PERM-16", "Add a test" in snap(), "the plan stands on the card"); shot("card-plan")
    new("sc:sub cards", 3); row_("PERM-18", find("perm-allow"), "a subagent's request in the parent chat")
    press(find("-perm-picker")); time.sleep(0.5); shot("card-access"); print("   picture card-access: PERM-13 (an explanation for each mode), PERM-15 (is plan mode there?)"); key("Escape")


def row_at(y0):
    """The title of the sidebar row at a height."""
    for m in re.finditer(r'"([^"]*)" key=trow\S* .*?bounds=[\d.-]+,([\d.-]+),[\d.]+x([\d.]+)', snap("--full")):
        if float(m[2]) <= y0 < float(m[2]) + float(m[3]):
            return m[1]


def tree(title):
    """The folder in which a thread works."""
    return pathlib.Path(db(f"select worktree_path from threads where title='{title}' collate nocase order by created_at desc limit 1"))


def more_rows():
    """Rows that were judged by hand in the first run."""
    new("sc:x other", 1.5); open_thread("sc:ask three cards") if row("sc:ask three cards") else None
    open_thread("sc:x other"); typ("abc"); time.sleep(0.3); row_("COMP-01 (open a chat)", field() == "abc", field())
    key("ctrl+n"); time.sleep(0.7); typ("abc"); time.sleep(0.3); row_("COMP-01 (start page)", field() == "abc", field())
    new("sc:ask focus", 2); hit('"Green" key=clarify'); time.sleep(0.3); hit('"Confirm"'); time.sleep(2.5); typ("after"); time.sleep(0.3); row_("COMP-02", field() == "after", f"typed after an answer with the mouse: {field()!r}"); put("")
    new("sc:perm focus", 2); hit('"Allow" key=perm-allow'); time.sleep(2.5); typ("after"); time.sleep(0.3); row_("COMP-02 (approval)", field() == "after", f"typed after Allow with the mouse: {field()!r}"); put("")
    new("sc:longtool other", 2); put("the other way"); key("ctrl+shift+Return"); time.sleep(0.8); s = snap(); shot("other-way")
    row_("COMP-16", "Queued follow-ups" in s and running(), "Ctrl+Shift+Enter queues while Enter steers")
    put("a draft"); n = len(got()); press(find('"Stop"')); time.sleep(1)
    key("ctrl+comma"); time.sleep(1); press("ssec-models"); time.sleep(0.6); hit(r'\[radio\] "New line"'); time.sleep(0.5)
    new("sc:x swap", 0.5, send=False); key("shift+Return"); time.sleep(2); sent = header(); put("one"); key("Return"); typ("two"); time.sleep(0.3)
    row_("COMP-05 (setting)", sent == "sc:x swap" and "\\n" in field(), f"Shift+Enter sent {sent!r}, Enter gave {field()!r}"); put("")
    key("ctrl+comma"); time.sleep(1); press("ssec-models"); time.sleep(0.6); hit(r'\[radio\] "Send'); time.sleep(0.5)
    new("sc:x paste", 1.5); big = "".join(f"line {i} of a big log\n" for i in range(3000)); n = len(got())
    subprocess.run(["xclip", "-selection", "clipboard", "-i"], input=big, text=True, env=ENV, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    put("look: "); key("ctrl+v"); key("Return"); time.sleep(4); last = str(got()[-1]) if len(got()) > n else ""; shot("paste-sent")
    row_("COMP-18", last, "sent right after the paste, without a second Enter")
    print("   COMP-19, what the agent got:", len(last), last[-400:])
    put(""); press(find("-model-picker")); time.sleep(0.4); typ("hai"); time.sleep(0.4); key("Return"); time.sleep(0.5); row_("COMP-24 (Enter)", "Model: Haiku" in snap(), "Enter takes the marked model"); key("Escape")
    new("/plan", 1, send=False); key("Return"); time.sleep(0.6); shot("plan-start"); put("sc:plan more"); key("Return"); time.sleep(3); s = snap(); shot("plan-on")
    row_("PERM-15", re.search(r'"[^"]*Plan mode[^"]*" key=\S*chat-thr', s) or "Plan mode" in s, "pictures plan-start and plan-on: does the composer show it?")
    n = len(got()); hit('"Carry out plan"'); time.sleep(5); s = snap(); shot("plan-done")
    row_("PERM-17", "The work of the plan is done" in s and "Plan mode" not in s and len(got()) == n, "picture plan-done: the work ran without a message, plan mode is off")
    new("sc:plan changes", 3); hit("plan-changes"); typ("no test please"); time.sleep(0.4); hit('"Ask for changes"'); time.sleep(3); row_("PERM-16 (changes)", "no test please" in texts()[-3:], "the agent gets what to change")
    open_thread("sc:x paste"); stop(); start(); time.sleep(2); row_("LIST-06", header() == "sc:x paste", f"opens with {header()!r}")


def list_rows():
    new("sc:title please", 5); row_("LIST-04", header() == "Written title of the check", header())
    new("sc:gap list", 1); new("sc:perm list", 1); new("sc:plan list", 2.5); new("sc:err list", 1); new("sc:longtool list", 1); new("sc:x mine", 8)
    s = snap("--full"); shot("list")
    row_("LIST-03", all(t in s for t in ("Approve plan", "Allow Bash", "API Error: 500")) , "plan, approval and failure are named")
    print("   picture list: LIST-01 (sc:gap list ended unseen: is there a mark?), LIST-02 (sc:longtool list shows that it works)")
    menu("sc:x mine", "Rename"); key("ctrl+a"); typ("no"); key("Escape"); time.sleep(0.5); kept = header() == "sc:x mine"
    menu("sc:x mine", "Rename"); key("ctrl+a"); typ("Renamed by hand"); click(560, 450); time.sleep(0.8)
    row_("LIST-05", kept and header() == "Renamed by hand", header())
    key("ctrl+k"); time.sleep(0.6); typ("gap list"); time.sleep(0.8); shot("palette"); key("Return"); time.sleep(1)
    row_("LIST-08", header() == "sc:gap list", f"Enter opened {header()!r}, the message field has {field()!r}")
    new("sc:bg secs=6 move", 1.5); open_thread("sc:gap list", 0.5); ui("wheel", "key=sb-threads-scroll", "0", "-5000"); time.sleep(0.4)
    aim = "sc:err list"; x, y, w, h = bounds(rf'"{aim}" .*key=trow'); x, y = int(x + 60), int(y + h / 2)
    move(x, y); time.sleep(10); move(x + 2, y); click(x + 2, y); time.sleep(1); at = bounds(rf'"{aim}" .*key=trow')
    row_("LIST-07", header() == aim, f"aimed at {aim!r}, opened {header()!r}"); move(900, 400); time.sleep(0.6)
    print("   the row was at", y, "stood at", at[1] + at[3] / 2, "and after the mouse left at", (bounds(rf'"{aim}" .*key=trow') or [0, 0])[1])
    print("   the times in the list tick only when something happens: compare a row with the time in its chat after two idle minutes")


def new_rows():
    open_thread("sc:gap list"); key("ctrl+n"); time.sleep(0.6); typ("typed"); time.sleep(0.4)
    row_("NEW-01", field() == "typed", f"typed without a click: {field()!r}")
    s = snap(); row_("NEW-03", all(k in s for k in ("Host: ", "Project: webshop", "Base branch: ")), "computer, project and branch")
    tap("key=home-runon-btn"); s = snap(); row_("NEW-04", "New Worktree" in s and "Current Checkout" in s, "both to choose from"); key("Escape")
    put("an unsent draft"); open_thread("sc:gap list"); key("ctrl+n"); time.sleep(0.8)
    row_("NEW-02", field() == "an unsent draft", repr(field()))
    new("sc:edit archive", 5); w = tree("sc:edit archive"); menu("sc:edit archive", "Archive"); time.sleep(2)
    row_("NEW-05", (w / "notes.txt").exists(), "uncommitted changes are there after archiving")


def diff_rows():
    import json
    new("sc:edit diff", 5); s = snap(); row_("DIFF-01 (first turn)", "Diff stat +4" in s, "the count at the composer")
    put("only a question"); key("Return"); time.sleep(4); left = len(sh("git", "-C", tree("sc:edit diff"), "status", "--short").splitlines())
    row_("DIFF-01 (next turn)", "Diff stat" in snap(), f"the count after a turn without changes, with {left} uncommitted file"); shot("diff-later")
    hit("Diff stat"); time.sleep(1.5); (tree("sc:edit diff") / "other.txt").write_text("other\n"); press(find("diff-refresh")); time.sleep(1.5)
    b = bounds(r'insertion\] "TWO'); move(int(b[0] + 20), int(b[1] + 8)); time.sleep(0.4); click(int(b[0] - 36), int(b[1] + 10)); time.sleep(0.8)
    typ("say it better"); time.sleep(0.3); key("Return"); time.sleep(3)
    row_("DIFF-02", "notes.txt:2" in str(got()[-1]["message"]["content"]), str(got()[-1]["message"]["content"]))
    press(find("diff-git-commit")); time.sleep(0.8); s = snap(); shot("commit"); row_("DIFF-03", "checkBox" in s[s.find("diff-commit-msg"):], "files to choose from"); press(find("diff-commit-cancel"))
    new("sc:edit pr", 5)
    pr = [dict(number=7, title="Fix the cart total", headRefName=db("select branch from threads where title='sc:edit pr' collate nocase order by created_at desc limit 1"),
               statusCheckRollup=[dict(__typename="CheckRun", name="unit tests", status="COMPLETED", conclusion="FAILURE")])]
    (RUN / "pr.json").write_text(json.dumps(pr)); time.sleep(62); put("x"); key("Return"); time.sleep(4); s = snap(); shot("pr")
    row_("DIFF-04", re.search(r"#7 Fix the cart total[^\n]* open", s), "the state in the thread's overview")
    row_("DIFF-05 (seen)", "unit tests" in s, "the failed check is named in the thread")
    press(find(r"#7 Fix the cart total")); time.sleep(2.5); shot("pr-open"); print("   picture pr-open: is there one action that hands the failed check to the agent?")
    pr[0]["state"] = "MERGED"; (RUN / "pr.json").write_text(json.dumps(pr)); time.sleep(75); row_("DIFF-04 (open page)", "merged" in route().lower(), "the open page of the pull request follows GitHub")


def back_rows():
    n = len(notices()); new("sc:subs back", 6); s = snap(); shot("subs")
    row_("BACK-01 (rows)", "Check the cart" in s and "Check the search" in s, "a row for each subagent")
    row_("BACK-01 (own text)", "The subagent looked" not in s, "a subagent's text doesn't stand among the agent's own")
    new("sc:bg secs=12 back", 3); s = snap(); row_("BACK-02", "Watch the build" in s and re.search(r'"Stop', s), "the running command by its name"); shot("background")
    open_thread("sc:subs back"); time.sleep(16); new("sc:gap unseen", 0.6); open_thread("sc:subs back"); time.sleep(12)
    mine = [x for x in notices()[n:] if x[1].lower() == "sc:gap unseen"]
    new("sc:gap watched", 12)
    row_("BACK-04", len(mine) == 1 and not [x for x in notices()[n:] if x[1].lower() == "sc:gap watched"], f"unseen: {mine}, watched: none")
    if mine:
        click_notice(mine[0][0]); time.sleep(1.2); row_("BACK-07", header() == "sc:gap unseen", header())
    new("sc:ask back", 0.1); open_thread("sc:subs back"); time.sleep(7); row_("BACK-05", len([x for x in notices() if x[1].lower() == "sc:ask back"]) >= 1, notices()[-1])
    n = len(notices()); new("sc:longtool back", 2); press(find('"Stop"')); time.sleep(2); stop(); start(); time.sleep(4); more = [x for x in notices()[n:] if x[1].lower() == "sc:longtool back"]; row_("BACK-06", not more, f"nothing about it after a stop and a restart: {more}")


def grow_rows():
    """CHAT-02 where only a little was scrolled while the reply grew."""
    new("sc:slow n=16 grow", 7); wheel(-3); time.sleep(0.5)
    line = [l for l in snap("--full").splitlines() if '[text] "This is paragraph' in l and "offscreen" not in l][1]; words = re.escape(re.search(r'"(This is paragraph \d+ of)', line)[1])
    a = y(rf'\[text\] "{words}'); time.sleep(3); b = y(rf'\[text\] "{words}'); new("sc:x beside", 1.2); open_thread("sc:slow n=16 grow", 1.2); c = y(rf'\[text\] "{words}')
    row_("CHAT-02 (small scroll)", c is not None and abs(b - c) < 3, f"y {a}, later {b}, after coming back {c}"); wait_end()


def held_rows():
    """CONN-04: the queue after the hub ended, and how it goes on."""
    new("sc:slow n=20 held", 3)
    for q in ("waits one", "waits two"):
        put(q); press(find('"Queue"')); time.sleep(0.6)
    said = lambda: [str(m["message"]["content"]) for m in got()]
    waits = lambda: [w for w in ("waits one", "waits two") for m in said()[n:] if w in m]
    n = len(got())
    for p in hub_pids():
        os.kill(p, signal.SIGKILL)
    time.sleep(14); s = snap(); shot("held"); row_("CONN-04", "waits one" in s and "waits two" in s and re.search("[Pp]aused", s) and not waits(), f"sent: {waits()}; it says: {re.findall(r'\"([^\"]*[Pp]aused[^\"]*)\"', s)}")
    wait_end(60); time.sleep(3); row_("CONN-04 (turn over)", not waits() and "waits one" in snap(), f"sent after the picked up turn: {waits()}")
    put("sc:x go on"); key("Return"); time.sleep(9); row_("CONN-04 (goes on)", waits() == ["waits one", "waits two"], f"after a new message: {waits()}")


def conn_rows():
    """The hub ends during a turn; then the app at a hub whose line is cut."""
    import json
    new("sc:slow n=20 conn", 3)
    for q in ("waits one", "waits two"):
        put(q); press(find('"Queue"')); time.sleep(0.6)
    n = len(got())
    for p in hub_pids():
        os.kill(p, signal.SIGKILL)
    time.sleep(14); s = snap(); shot("hub-ended")
    row_("CONN-03", "paragraph 1 of" in s and re.search("restart|continu", " ".join(texts()), re.I), f"the reply stays: {'paragraph 1 of' in s}; it says: {[t for t in texts() if t == 'Stopped']}")
    new("sc:longtool quit", 2); quit_window(); time.sleep(1.5); row_("CONN-05", "Active Agent Runs" in sh("wmctrl", "-l"), "asked before quitting with work under way")
    sh("xdotool", "search", "--name", "Active Agent Runs", "windowactivate"); key("Escape"); time.sleep(1); stop()
    with open(RUN / "daemon.log", "a") as f:
        subprocess.Popen([NOVA, "daemon", "--data-dir", str(DATA)], env=ENV, stdin=subprocess.DEVNULL, stdout=f, stderr=f, start_new_session=True)
    time.sleep(3); pair = json.loads(sh(NOVA, "pair", "--data-dir", DATA, "--json"))
    wire = Wire(27999, int(pair["localAddress"].rsplit(":", 1)[1])); SOCK.unlink(missing_ok=True); (RUN / "home2").mkdir(exist_ok=True)
    far = RUN / f"far{int(time.time())}"
    hub = hub_pids()[0]; os.kill(hub, signal.SIGSTOP)  # a hub that takes a while
    with open(RUN / "gui2.log", "a") as f:
        gui = subprocess.Popen([NOVA, "--data-dir", str(far), "--hub", "http://127.0.0.1:27999", "--hub-pair", pair["code"]], env=ENV | {"HOME": str(RUN / "home2")}, stdin=subprocess.DEVNULL, stdout=f, stderr=f)
    try:
        while not (SOCK.exists() and win()):
            time.sleep(0.1)
        ui("open", "--socket", SOCK); time.sleep(1); shot("first-start"); row_("LIST-09", "No threads" not in snap(), "while the list isn't there yet, see picture first-start"); os.kill(hub, signal.SIGCONT); time.sleep(5)
        new("sc:x far", 3); put("a draft"); wire.cut(); time.sleep(2); s = snap()
        row_("CONN-01", "Reconnecting" in s and "sc:x far" in s and field() == "a draft", "says so, and keeps the messages and the draft")
        put("sent while cut"); key("Return"); time.sleep(4); shot("cut"); n = len(got()); wire.mend(); time.sleep(15)
        row_("CONN-02", len(got()) == n + 1, texts()[-4:])
    finally:
        os.kill(hub, signal.SIGCONT); gui.terminate(); gui.wait(); start()


def set_rows():
    import json
    at = lambda h: time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + h * 3600))
    (RUN / "usage.json").write_text(json.dumps(dict(session={}, subscription_type="max", rate_limits_available=True, rate_limits=dict(five_hour=dict(utilization=54, resets_at=at(2)), seven_day=dict(utilization=81, resets_at=at(70))))))
    stop(); start(); time.sleep(2); new("sc:x tokens=120000 meter", 3); s = snap(); b = bounds("key=ctx-meter"); move(int(b[0] + 20), int(b[1] + 8)); time.sleep(1.5); shot("meter")
    new("sc:ask meter", 2.5); b = bounds("key=ctx-meter"); move(int(b[0] + 20), int(b[1] + 8)); time.sleep(1.5); shot("meter-first"); m = re.findall(r'"([^"]*(?:ontext|reported)[^"]*)"', snap("--full"))
    row_("SET-01 (first)", any("not reported" in x for x in m) and not any(re.search(r"[Cc]ontext.*%", x) for x in m), f"before the agent's first report: {m[:6]}"); open_thread("sc:x tokens=120000 meter", 1)
    row_("SET-01", "(60%)" in s, "picture meter: does the hover give the numbers?")
    row_("SET-02", "Claude Code usage limits" in s, "picture meter: the ring at the foot of the sidebar")
    hit('key="?sb-usage-btn'); time.sleep(1); s = snap(); shot("usage"); row_("SET-03", "54%" in s and "81%" in s and s.count("Resets in") == 2, "each limit with its reset"); key("Escape")
    (RUN / "usage.json").rename(RUN / "usage.off"); stop(); start(); time.sleep(2); hit('key="?sb-usage-btn'); time.sleep(1); s = snap(); shot("no-usage")
    row_("SET-04", "Claude Code usage" in s and "returned no usage" in s and not re.search(r'"0%"', s), "without numbers, with the reason"); key("Escape")


def restart_rows():
    new("sc:x restart", 1.5); put("before quitting"); stop(); start(); open_thread("sc:x restart", 1.2)
    row_("COMP-04", "before quitting" in field(), repr(field()))


def popen(title, wait=0.9):
    if not find("mobile-inbox-search"):
        press(find(r'\[button\] "Back') or find('"Inbox')); time.sleep(0.5)
    ui("fill", "key=mobile-inbox-search", title); time.sleep(0.6)
    press(find(rf'"{re.escape(title)}, .*key=row-')); time.sleep(wait)


def psend(text, wait):
    put(text); press("mobile-action-btn"); time.sleep(wait)


def phone_rows():
    """Needs the chats of the group chat, and PHONE=1."""
    popen("sc:tools check"); press(find("m-hdr-cluster")); time.sleep(0.4); shot("phone-tools")
    row_("CHAT-14", "mcp__" not in snap(), "no internal tool names")
    popen("sc:err check"); row_("CHAT-26", "API Error: 500" in snap(), "the reason of the failure"); shot("phone-error")
    popen("sc:compact check"); psend("sc:slow n=9 phone", 1.5)
    row_("COMP-07", "Stop run" in snap(), "Stop while the field is empty"); put("x"); row_("COMP-07", "Send message" in snap(), "Send while text is in it"); put("")
    time.sleep(3); wheel(-6, 200, 400); time.sleep(0.6); row_("CHAT-05", find("mobile-jump-latest"), "a button to the end")
    psend("late one", 0.8); press("mobile-action-btn"); time.sleep(1.5); shot("phone-stopped")
    popen("sc:edit check"); put("a draft"); popen("sc:code check"); row_("COMP-03 (other chat)", not field(), repr(field())); popen("sc:edit check"); row_("COMP-03 (draft)", field() == "a draft", repr(field()))
    psend("sc:ask three phone", 2); press(find('"Green"')); press(find("clarify-step-next")); time.sleep(0.4); popen("sc:code check"); popen("sc:edit check")
    row_("PERM-11", "Which size" in snap(), "still at the second question after leaving the chat")
    press("mobile-action-btn"); time.sleep(1.5); psend("sc:plan phone", 2.5); row_("PERM-16", "Add a test" in snap(), "the plan stands on the card"); shot("phone-plan")
    press(find("mobile-access-pill")); time.sleep(0.6); row_("PERM-15 (picker)", "Plan mode" in snap(), "plan mode in the access sheet"); shot("phone-access"); click(190, 90)


def phonemore_rows():
    """Rows of the phone that were judged by hand in the first run."""
    names = lambda p: [x[:80] for x in re.findall(r'\[(?:text|button)\] "([^"]*)"', snap()) if re.search(p, x)]
    popen("sc:tools check"); press(find('"Thread menu"')); time.sleep(0.6); press(find('"Find in chat"')); time.sleep(0.8); typ("Cart total is wrong"); time.sleep(1.2); found = find('"1 of 1"') or '"1 of 1"' in snap(); shot("phone-find"); key("Escape"); time.sleep(0.5)
    row_("CHAT-35", found and not find("mobile-chat-find"), f"1 of 1: {bool(found)}, then Escape")
    popen("sc:x other"); psend("sc:slow n=9 phoneseven", 0.8); ys = [y(r'\[text\] "sc:slow n=9 phoneseven') for _ in range(4) if not time.sleep(0.6)]
    row_("CHAT-07", ys[0] and ys[0] < 160 and len(set(ys)) == 1, f"y of the own message as the reply grows: {ys}"); time.sleep(6)
    wheel(-6, 200, 400); time.sleep(0.8); at = lambda: next((l.split('"')[1][:24], y(re.escape(l.split('"')[1][:24]))) for l in snap("--full").splitlines() if '[text] "This is paragraph' in l and "offscreen" not in l)
    a = at(); popen("sc:code check"); popen("sc:x other", 1.2); b = at(); row_("CHAT-02", a[0] == b[0] and abs(a[1] - b[1]) < 4, f"{a} / {b}")
    popen("sc:longtool pause"); s = snap(); row_("COMP-14", re.search("paused", s, re.I), names("Queued|Runs next")); row_("COMP-11", re.search('"Edit[^"]*queue', s, re.I), "edit beside Send now and Cancel")
    popen("sc:x second"); psend("sc:perm phone", 2.5); at = len(LOG.read_text()); hit("m-perm-reason-"); time.sleep(0.4); typ("use npm pack instead"); time.sleep(0.4); shot("phone-reason"); press(find("perm-deny") or find('"Deny"')); time.sleep(2)
    l = agent_got("use npm pack instead", at); shot("phone-reason-after"); row_("PERM-05", len(l) == 1 and '"deny"' in l[0], l[0][-200:] if l else None); wait_end()
    psend("sc:plan phone", 3); shot("phone-plan-twice"); n = len([x for x in snap().splitlines() if '"Carry out plan"' in x]); row_("PERM-16 (once)", n == 1, f"the plan stands there {n} times")
    popen("sc:code check"); popen("sc:x second", 1.5); hit('"Carry out plan"'); time.sleep(5); row_("PERM-17", names("The work of the plan is done") and not names("Plan mode"), names("Approved|done"))
    psend("sc:longtool search", 2); press(find(r'\[button\] "Back')); time.sleep(0.6); ui("fill", "key=mobile-inbox-search", "x second"); time.sleep(0.8); row_("LIST-08", names("x second"), "a working thread, searched from the Inbox tab"); ui("fill", "key=mobile-inbox-search", "")
    press(find('"New (thread|chat)')); time.sleep(1.2); typ("typed"); time.sleep(0.4); row_("NEW-01", field() == "typed", repr(field())); press(find(r'\[button\] "Back')); time.sleep(0.5)
    popen("sc:code check"); sh("wmctrl", "-ir", win(), "-e", "0,0,0,1024,800"); time.sleep(1.5); shot("phone-wide"); row_("PHONE-02 (wide)", find("mobile-inbox-search"), "the list beside the chat at 1024 points"); sh("wmctrl", "-ir", win(), "-e", "0,0,0,390,844"); time.sleep(1)


def phoneconn_rows():
    """The phone at a hub whose line is cut. Pairs the phone anew."""
    for p in pids():
        os.kill(p, signal.SIGTERM)
    time.sleep(1.5); (RUN / "phone").rename(RUN / f"phone-{int(time.time())}")
    wire = start_phone(27998)
    popen("sc:code check"); put("a draft"); wire.cut(); time.sleep(3); s = snap(); shot("phone-cut")
    row_("CONN-01", re.search("Reconnecting|[Oo]ffline|No connection", s) and field() == "a draft", str(re.findall(r'"([^"]*(?:Reconnect|ffline|onnection)[^"]*)"', s)))
    n = len(got()); psend("sent while cut", 3); shot("phone-unsent"); print("   it says:", [x for x in re.findall(r'\[(?:text|button)\] "([^"]*)"', snap())][-8:]); wire.mend(); time.sleep(20); s = snap(); shot("phone-mended")
    row_("CONN-02", sum("sent while cut" in str(m) for m in got()[n:]) == 1, f"messages the agent got after the return: {len(got()) - n}")
    row_("CONN-01 (back)", not re.search("Reconnecting|[Oo]ffline", s), "the text goes once it is back")


def busy():
    return re.search(r'key=chat-thr\S+-stop|"Stop run"', snap())


def turn(prompt):
    """The rows of the chat below the last message with this text, on the desktop and on the phone."""
    s = re.split(r"\[textField\]", snap()[snap().find("[list] key="):])[0]
    rows = [re.sub(r"( Opus)?( Sent)? (Just now|\d+\w* ago).*", "", n) for n in re.findall(r'\[listItem\] "([^"]*)"', s)]
    last = max((i for i, r in enumerate(rows) if r.startswith(prompt)), default=None)
    return rows[last + 1:] if last is not None else []


def watch(prompt, name, limit=30):
    """Sends a message and looks at its turn all the time until it ends, as [seconds, rows]."""
    if PHONE:
        put(prompt); press("mobile-action-btn")
    else:
        new(prompt, 0)
    at, seen, idle = time.time(), [], 0
    while time.time() - at < limit and idle < 12:
        seen.append((round(time.time() - at, 1), turn(prompt)))
        idle = 0 if busy() else idle + 1
        time.sleep(0.12)
        if len(seen) == 15:
            shot(f"{name}-live")
    shot(f"{name}-end")
    changes = [x for i, x in enumerate(seen) if not i or x[1] != seen[i - 1][1]]
    (RUN / f"{name}.txt").write_text("\n".join(f"{t} {r}" for t, r in changes))
    return seen


ORDER = ["Thinking I should", "FIRST text", "Ran a command", "Thinking Now the cart", "SECOND text", "Read a file", "THIRD text"]
CLOCK = r"\b\d+(?:\.\d+)?\s?s(?:ec\w*)?\b|\b\d+:\d\d\b"


def in_order(rows):
    """The steps of sc:order among the rows, and whether they stand in the order in which they happened, each once."""
    got_ = [w for r in rows for w in ORDER if r.startswith(w)]
    return got_ == [w for w in ORDER if w in got_], got_


def turn_rows():
    """The rows about one turn: the same checks for the desktop and, with PHONE=1, for the phone."""
    side = "phone-" if PHONE else ""
    if PHONE:
        popen("sc:x turns")
    else:
        new("sc:x turns", 0.5); new("sc:tools turn", 0.5)
    p = "sc:order turn"; seen = watch(p, side + "turn-order"); live = [r for _, r in seen]; end = live[-1]
    wrong = [r for r in live if not in_order(r)[0]]
    row_("CHAT-10 (live)", not wrong and in_order(end)[1] == ORDER, f"{len(live)} looks, wrong order in {len(wrong)}: {wrong[:1]}")
    early = [" ".join(r) for t, r in seen if 0.5 < t < 3]; clocks = [m[0] for m in (re.search(CLOCK, x) for x in early) if m]
    row_("CHAT-12", len(clocks) == len(early) and len(set(clocks)) >= 2, f"beside the status in the first 3 s: {sorted(set(early))}")
    folded = [r for r in end if re.search(CLOCK, r) and not r.startswith("THIRD")]
    row_("CHAT-13", not any("Thinking…" in r for r in end) and len(end) == 2 and end[1].startswith("THIRD") and len(folded) == 1, f"rows at the end: {[r[:24] for r in end]}")

    p = "sc:gap turn"; seen = watch(p, side + "turn-gap")
    first = next(t for t, r in seen if any("New text" in x for x in r))  # it streams for 6.4 s
    flow = [x for x in seen if first <= x[0] < first + 5.5]
    left = [x for x in flow if any(r.startswith("Thinking") for r in x[1])]
    row_("CHAT-09", len(flow) > 25 and not left, f"{len(flow)} looks while text streamed, a Thinking line in {len(left)}: {left[:1]}")

    p = "sc:retry turn"; seen = watch(p, side + "turn-retry")
    said = [[x for x in r if re.search("retry|retries|overload|attempt|again", x, re.I)] for t, r in seen if 1 < t < 12]
    row_("CHAT-27", all(len(x) == 1 for x in said) and len({x[0] for x in said if x}) > 1, f"lines about the retry: {sorted({len(x) for x in said})}, {sorted({y for x in said for y in x})[:3]}; shown: {seen[len(seen) // 2][1]}")

    p = "sc:fail turn"; end = watch(p, side + "turn-fail")[-1][1]
    marked = [r for r in end if "failed" in r and not r.startswith("The build")]
    hit(r'\[button\] "Ran a command · 1 failed'); time.sleep(0.6)
    hit(r'\[button\] "Ran npm run build' if PHONE else r"\[button\].* key=trow-head-"); time.sleep(0.8)
    s = snap(); n = len([l for l in s.splitlines() if "[text]" in l and "SyntaxError" in l]); shot(side + "turn-failed")
    row_("CHAT-17", marked and n, f"marked: {marked}; after a click the error text stands there {n} times")
    if PHONE:
        key("Escape"); time.sleep(0.6)

    popen("sc:tools turn") if PHONE else open_thread("sc:tools turn"); hit(r'\[button\] "(Ran|Read|Used|Searched)[^"]*·'); time.sleep(0.6); shot(side + "turn-tools")
    s = snap(); at = [s.find(w) for w in ("I look around", "npm test", "README.md", "Searched for", "**/*.js", "example.com", "All tools are done")]
    row_("CHAT-10 (many tools)", -1 not in at and at == sorted(at), at)
    row_("CHAT-14 (search)", re.search(r'Searched for[^\n]{0,4}total', s), re.findall(r'"(Searched for[^\n]{0,60})', s)[:1])


def turnagain_rows():
    """Is the turn of the group turn still in order in another chat and back, and after a restart of app and hub?"""
    chat_ = "sc:x turns" if PHONE else "sc:order turn"
    go = popen if PHONE else open_thread
    go("sc:tools turn"); go(chat_, 1.2)
    ok, seen = scroll_order(); row_("CHAT-10 (back in the chat)", ok, seen)
    stop(); start_phone() if PHONE else start()
    go(chat_, 1.5)
    ok, seen = scroll_order(); shot(("phone-" if PHONE else "") + "turn-again"); row_("CHAT-10 (after a restart)", ok, seen)


def scroll_order():
    """Reads sc:order from the top of the chat to its end, as only the rows on the screen are in the snapshot."""
    x, y_ = (200, 400) if PHONE else (560, 450)
    wheel(-60, x, y_); time.sleep(0.6)
    all_, ok = [], True
    for _ in range(12):
        s = re.split(r"\[textField\]", snap()[snap().find("[list] key="):])[0]
        good, part = in_order(re.findall(r'\[listItem\] "([^"]*)"', s))
        ok = ok and good
        all_ += [w for w in part if w not in all_]
        if len(all_) == len(ORDER):
            break
        wheel(3, x, y_); time.sleep(0.3)
    return ok and all_ == ORDER, all_


GROUPS = dict(turn=turn_rows, turnagain=turnagain_rows, reason=reason_row, keys=keys_row, grow=grow_rows, held=held_rows, chat=chat_rows, scroll=scroll_rows, composer=composer_rows, queue=queue_rows, cards=cards_rows, restart=restart_rows, more=more_rows, list=list_rows, new=new_rows, diff=diff_rows, back=back_rows, conn=conn_rows, set=set_rows, phone=phone_rows, phonemore=phonemore_rows, phoneconn=phoneconn_rows)

if __name__ == "__main__":
    fresh = not DATA.exists()
    if not win():
        start_phone() if PHONE else start()
    if fresh:
        add_project()
    for name in sys.argv[1:] or ["phone", "turn", "turnagain", "phonemore", "phoneconn"] if PHONE else sys.argv[1:] or [g for g in GROUPS if not g.startswith("phone")]:
        t = time.time()
        try:
            GROUPS[name]()
        except Exception:
            traceback.print_exc()
            shot("broken-" + name)
            print(f"group {name} BROKEN: rows after this point weren't checked")
        print(f"-- {name}: {time.time() - t:.0f} s")
    print(sum(ok for _, ok in SEEN), "ok,", sum(not ok for _, ok in SEEN), "different")

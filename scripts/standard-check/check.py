#!/usr/bin/env python3
"""Checks rows of docs/standard-behavior.md in the running app.

    check.py chat|scroll|composer|queue|cards|restart ...   (all without names)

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
    line = re.search(r'"(Thinking…[^"]*)"', s)
    time.sleep(2)
    line2 = re.search(r'"(Thinking…[^"]*)"', snap())
    row_("CHAT-12", line and line2 and line[1] != line2[1], f"status after 1 s and 3 s: {line and line[1]} / {line2 and line2[1]}")
    wait_end()
    t = texts()
    print("   order in the chat:", t[:7])
    tools = [i for i, x in enumerate(t) if "tool action" in x]
    first, second = (next((i for i, x in enumerate(t) if x.startswith(w)), 99) for w in ("FIRST", "SECOND"))
    row_("CHAT-10", any(first < i < second for i in tools), "the first tool call stands between the first and the second text")
    row_("CHAT-13", tools and any("·" in t[i] for i in tools), t[tools[0]] if tools else "")
    new("sc:gap check", 7.5)
    row_("CHAT-09", "Thinking…" not in snap(), "no status line while text streams")
    for n in ("fail", "err", "edit", "code", "tools", "compact", "retry", "todo"):
        new(f"sc:{n} check", 0.5)
    seen = "".join(texts())
    for _ in range(3):
        open_thread("sc:retry check", 0.6)
        seen += "".join(texts())
        time.sleep(1)
    row_("CHAT-27", re.search("[Rr]etry(ing)?.*(\\d|overload)|overload", seen), "a line about the retry")
    open_thread("sc:todo check")
    s = snap()
    row_("CHAT-19", re.search(r"\d/5", s), "the agent's own to-do list with a count")
    open_thread("sc:order check")
    row_("CHAT-20", "No todos tracked" not in snap(), "no to-do panel without items")
    open_thread("sc:compact check")
    row_("CHAT-23", re.search("[Cc]ompacted|compaction (done|is)", " ".join(t for t in texts() if "Before" not in t and "After" not in t)), texts())
    open_thread("sc:fail check")
    press(find(r"cluster-\S+-hdr")); time.sleep(0.4)
    press(find("trow-out-btn")); time.sleep(0.4)
    row_("CHAT-17", "failed" in snap() and "SyntaxError" in snap(), "marked as failed, with the error text")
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
    key("ctrl+f"); time.sleep(0.5)
    row_("CHAT-35", find("[Ff]ind in|chat-find|chat-search"), "a search field after Ctrl+F")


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
    ident = rf" id={re.search(r'id=(\d+)', line)[1]}$"
    ys = [y(ident)]
    for _ in range(4):
        time.sleep(1); ys.append(y(ident))
    wait_end(); time.sleep(0.5); ys.append(y(ident))
    row_("CHAT-04", len(set(ys)) == 1, f"y of the paragraph being read: {ys}")
    new("sc:x other", 1.2)
    open_thread("sc:slow n=16 check")
    row_("CHAT-02", y(ident) and abs(y(ident) - ys[0]) < 3, f"y before {ys[0]}, after coming back {y(ident)}")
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


def cards_rows():
    new("sc:perm two cards", 2)
    s = snap()
    row_("PERM-01", 'key=perm-allow' in s and "key=perm-deny" in s, "Allow and Deny")
    row_("PERM-02", "LAST-WORD-OF-THE-COMMAND" in snap("--full") or bounds("perm-cmd"), "picture card-command"); shot("card-command")
    put("my draft"); press(find("perm-allow"))
    row_("PERM-03", "Build and pack" not in snap(), "the card is gone")
    time.sleep(1.6); row_("PERM-10", field() == "my draft", field())
    put("use npm pack instead"); press(find("perm-deny")); time.sleep(1.2)
    row_("PERM-05", "use npm pack" in " ".join(texts()), [t for t in texts() if "told" in t])
    new("sc:perm keys", 2); put(""); key("Return"); time.sleep(0.6); enter = not find("perm-allow"); key("Escape"); time.sleep(0.8)
    row_("PERM-06", enter and running(), f"Enter allowed: {enter}; Escape ended the whole turn: {not running()}")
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


def restart_rows():
    new("sc:x restart", 1.5); put("before quitting"); stop(); start(); open_thread("sc:x restart", 1.2)
    row_("COMP-04", "before quitting" in field(), repr(field()))


def popen(title, wait=0.9):
    if not find("mobile-inbox-search"):
        press(find(r'\[button\] "Back')); time.sleep(0.5)
    ui("fill", "key=mobile-inbox-search", title); time.sleep(0.6)
    press(find(rf'"{re.escape(title)}, .*key=row-')); time.sleep(wait)


def psend(text, wait):
    put(text); press("mobile-action-btn"); time.sleep(wait)


def phone_rows():
    """Needs the chats of the group chat, and PHONE=1."""
    popen("sc:order check"); t = re.findall(r'\[(?:text|button)\] "([^"]*)"', snap()); shot("phone-order")
    at = lambda w: next((i for i, x in enumerate(t) if w in x), 99)
    row_("CHAT-10", at("FIRST") < at("tool action") < at("SECOND"), "tools between the texts")
    popen("sc:tools check"); press(find("m-hdr-cluster")); time.sleep(0.4); shot("phone-tools")
    row_("CHAT-14", "mcp__" not in snap(), "no internal tool names")
    popen("sc:err check"); row_("CHAT-26", "API Error: 500" in snap(), "the reason of the failure"); shot("phone-error")
    popen("sc:compact check"); psend("sc:slow n=9 phone", 1.5)
    row_("CHAT-09", "Thinking…" not in snap(), "no status line while text streams")
    row_("COMP-07", "Stop run" in snap(), "Stop while the field is empty"); put("x"); row_("COMP-07", "Send message" in snap(), "Send while text is in it"); put("")
    time.sleep(3); wheel(-6, 200, 400); time.sleep(0.6); row_("CHAT-05", find("mobile-jump-latest"), "a button to the end")
    psend("late one", 0.8); press("mobile-action-btn"); time.sleep(1.5); shot("phone-stopped")
    popen("sc:edit check"); put("a draft"); popen("sc:code check"); row_("COMP-03 (other chat)", not field(), repr(field())); popen("sc:edit check"); row_("COMP-03 (draft)", field() == "a draft", repr(field()))
    psend("sc:ask three phone", 2); press(find('"Green"')); press(find("clarify-step-next")); time.sleep(0.4); popen("sc:code check"); popen("sc:edit check")
    row_("PERM-11", "Which size" in snap(), "still at the second question after leaving the chat")
    press("mobile-action-btn"); time.sleep(1.5); psend("sc:plan phone", 2.5); row_("PERM-16", "Add a test" in snap(), "the plan stands on the card"); shot("phone-plan")
    press(find("mobile-access-pill")); time.sleep(0.6); row_("PERM-15 (picker)", "Plan mode" in snap(), "plan mode in the access sheet"); shot("phone-access"); click(190, 90)


GROUPS = dict(chat=chat_rows, scroll=scroll_rows, composer=composer_rows, queue=queue_rows, cards=cards_rows, restart=restart_rows, phone=phone_rows)

if __name__ == "__main__":
    fresh = not DATA.exists()
    if not win():
        start_phone() if PHONE else start()
    if fresh:
        add_project()
    for name in ["phone"] if PHONE else sys.argv[1:] or [g for g in GROUPS if g != "phone"]:
        t = time.time()
        try:
            GROUPS[name]()
        except Exception:
            traceback.print_exc()
            shot("broken-" + name)
            print(f"group {name} BROKEN: rows after this point weren't checked")
        print(f"-- {name}: {time.time() - t:.0f} s")
    print(sum(ok for _, ok in SEEN), "ok,", sum(not ok for _, ok in SEEN), "different")

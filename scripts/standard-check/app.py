"""Starts Glitched Nova with a data folder of its own and drives its real window.

Linux with an X display, xdotool, wmctrl and ImageMagick. NOVA is a nova binary
built with `-tags e2e`, AUTOMATION the matching mygo-automation, RUN the folder
for all data. The agent is bin/claude in this folder, or the real one with
REAL=1.
"""
import os, pathlib, re, shutil, signal, subprocess, sys, time

HERE = pathlib.Path(__file__).resolve().parent
RUN = pathlib.Path(os.environ.get("RUN", pathlib.Path.home() / "stdcheck"))
NOVA = os.environ.get("NOVA", "/tmp/nvb/nova")
AUTOMATION = os.environ.get("AUTOMATION", "/tmp/nvb/mygo-automation")
PHONEBIN = os.environ.get("PHONEBIN", "/tmp/nvb/phone")
REAL = os.environ.get("REAL") == "1"
PHONE = os.environ.get("PHONE") == "1"  # drive the phone app of phone/build.sh
TITLE = "Nova Phone" if PHONE else "Glitched Nova"
DATA, SOCK, SHOTS, LOG = RUN / "data", RUN / ("phone.sock" if PHONE else "ui.sock"), RUN / "shots", RUN / "agent.log"
KEEP = ["XAUTHORITY", "LD_LIBRARY_PATH", "XDG_DATA_DIRS"]
if REAL:  # only then does the app get the login
    KEEP += ["ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST"]
ENV = {k: os.environ[k] for k in KEEP if k in os.environ} | {
    "HOME": str(RUN / "home"), "USER": "user", "SHELL": "/bin/bash", "LANG": "en_US.UTF-8", "TERM": "xterm-256color",
    "PATH": ("" if REAL else f"{HERE}/bin:") + "/usr/local/bin:/usr/local/go/bin:/usr/bin:/bin",
    "DISPLAY": os.environ.get("DISPLAY", ":0"), "XDG_RUNTIME_DIR": str(RUN / "rt"), "NOVA_DISABLE_KEYCHAIN": "1",
    "STANDIN_LOG": str(LOG), "MYGO_AUTOMATION": str(SOCK), "MYGO_AUTOMATION_SESSION": "phone" if PHONE else "std"}


def sh(*a, check=False, **k):
    return subprocess.run([str(x) for x in a], env=ENV, capture_output=True, text=True, check=check, **k).stdout


def pids():
    """The processes of this run's windows: the desktop app and the phone app."""
    mine = (f"{NOVA} --data-dir {DATA}", f"{PHONEBIN} {RUN / 'phone'}")
    return [int(l.split()[0]) for l in sh("ps", "-eo", "pid,args").splitlines() if l.split(None, 1)[1].rstrip() in mine]


def seed():
    for d in ("rt", "shots", "home", "work"):
        (RUN / d).mkdir(parents=True, exist_ok=True)
    (RUN / "rt").chmod(0o700)
    (RUN / "home/.gitconfig").write_text("[user]\n\tname = Test\n\temail = test@example.com\n[init]\n\tdefaultBranch = main\n[http]\n\tproxy = http://127.0.0.1:9\n")
    repo = RUN / "work/webshop"
    if not repo.exists():
        (repo / "src").mkdir(parents=True)
        (repo / "README.md").write_text("# webshop\n\nA small shop.\n")
        (repo / "src/cart.js").write_text("export function total(items) {\n  return items.length\n}\n")
        (repo / "src/app.js").write_text("import { total } from './cart.js'\n\nconst cart = []\ntotal(cart)\n" + "".join(f"// line {i}\n" for i in range(5, 200)))
        for a in (["init", "-q"], ["add", "."], ["commit", "-qm", "First version"], ["remote", "add", "origin", "https://github.com/acme-standin/webshop.git"]):
            sh("git", "-C", repo, *a, check=True)


def bus():
    """A D-Bus of its own with a stand-in for the desktop's notifications (see notifier.py)."""
    f = RUN / "bus"
    if not (f.exists() and sh("dbus-send", "--bus=" + f.read_text(), "--print-reply", "--dest=org.freedesktop.DBus", "/", "org.freedesktop.DBus.ListNames")):
        f.write_text(sh("dbus-daemon", "--session", "--fork", "--print-address").strip())
        ENV["DBUS_SESSION_BUS_ADDRESS"] = f.read_text()
        subprocess.Popen(["/usr/bin/python3", str(HERE / "notifier.py"), str(RUN / "notices.log")], env=ENV, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
        time.sleep(1)
    ENV["DBUS_SESSION_BUS_ADDRESS"] = f.read_text()


def notices():
    """The system notifications so far, as [id, title, body]."""
    import json
    f = RUN / "notices.log"
    return [json.loads(l) for l in f.read_text().splitlines()] if f.exists() else []


def click_notice(nid):
    bus()
    sh("dbus-send", "--session", "--type=method_call", "--dest=org.freedesktop.Notifications", "/org/freedesktop/Notifications", "standin.Test.Click", f"uint32:{nid}")


def start():
    seed()
    bus()
    SOCK.unlink(missing_ok=True)
    with open(RUN / "gui.log", "a") as f:
        subprocess.Popen([NOVA, "--data-dir", str(DATA)], env=ENV, stdin=subprocess.DEVNULL, stdout=f, stderr=f, start_new_session=True)
    for _ in range(80):
        time.sleep(0.25)
        if SOCK.exists() and win():
            break
    ui("open", "--socket", SOCK)
    time.sleep(1.5)


def quit_window():
    """Closes the window as a user does; the hub keeps running."""
    sh("wmctrl", "-ic", win())


def stop():
    """Ends the window first, or it would start the hub again."""
    for sig in (signal.SIGTERM, signal.SIGKILL):
        for p in pids():
            os.kill(p, sig)
        for _ in range(20):
            if not pids():
                break
            time.sleep(0.2)
    sh(NOVA, "stop", "--data-dir", DATA)


def win():
    for l in sh("wmctrl", "-l").splitlines():
        if TITLE in l:
            return l.split()[0]


def ui(*a):
    return sh(AUTOMATION, *a)


def snap(*a):
    return re.sub(r"\bSc:", "sc:", ui("snapshot", *a))  # titles get a capital


def press(key):
    return ui("press", f"key={key}", "--settle")


def focus(key):
    ui("focus", f"key={key}")


def key(*ks):
    for x in ks:
        sh("xdotool", "key", "--clearmodifiers", x)
        time.sleep(0.08)


def typ(s):
    sh("xdotool", "type", "--delay", "10", "--", s)


def click(x, y, b=1):
    sh("xdotool", "mousemove", "--window", win(), x, y, "click", b)


def move(x, y):
    sh("xdotool", "mousemove", "--window", win(), x, y)


def wheel(n, x=560, y=500):
    move(x, y)
    sh("xdotool", "click", "--repeat", abs(n), "--delay", "15", 4 if n < 0 else 5)


def shot(name):
    sh("import", "-window", win(), SHOTS / f"{name}.png")


def db(q):
    return sh("sqlite3", "-readonly", DATA / "nova.sqlite", q).strip()


def add_project():
    key("ctrl+k"); time.sleep(0.5)
    typ(">add project"); time.sleep(0.6)
    key("Return"); time.sleep(0.8)
    focus("add-proj-folder-path")
    typ(str(RUN / "work/webshop")); time.sleep(1)
    press("add-proj-folder-submit"); time.sleep(1)


def new(prompt, wait=1.0, project="webshop", send=True):
    """Starts a thread from the start page, as with the keyboard and the mouse."""
    key("ctrl+n"); time.sleep(0.7)
    if project and f'"Project: {project}"' not in snap("-i"):
        press("home-proj-btn"); time.sleep(0.4)
        typ(project); time.sleep(0.4)
        key("Return"); time.sleep(0.4)
    put(prompt)
    if send:
        key("Return")
    time.sleep(wait)


def route(width=230):
    s = snap()
    return "\n".join(l[:width] for l in s[s.find("nova-route-outlet"):].splitlines())


def row(title):
    m = re.search(r'"%s[^\n]*key=(trow-\S+)' % re.escape(title), snap())
    return m and m[1]


def open_thread(title, wait=0.8):
    """Opens a thread with its row in the sidebar."""
    press(row(title))
    time.sleep(wait)


def chat():
    """The texts of the chat, without the copy and edit buttons."""
    s = route(400)
    s = s[s.find("key=chat-list"):]
    return "\n".join(l for l in s.splitlines() if not re.search(r"umsg-(copy|edit|retry|fork|time)|amsg-(copy|quote|time)", l))


def find(pattern, s=None):
    """The key of the first element whose snapshot line matches."""
    for l in (s or snap()).splitlines():
        if re.search(pattern, l):
            m = re.search(r"key=(\"[^\"]*\"|\S+)", l)
            if m:
                return m[1]


def bounds(pattern):
    """x, y, w, h of the first element whose line in the full snapshot matches."""
    for l in snap("--full").splitlines():
        m = re.search(r"bounds=(-?[\d.]+),(-?[\d.]+),([\d.]+)x([\d.]+)", l)
        if m and re.search(pattern, l):
            return [float(v) for v in m.groups()]


def hit(pattern):
    """A real mouse click on the middle of an element."""
    x, y, w, h = bounds(pattern)
    click(int(x + w / 2), int(y + h / 2))


def clip():
    return sh("xclip", "-selection", "clipboard", "-o", timeout=5)


def btn():
    """The names of the send, stop, queue and steer buttons beside the field."""
    return [re.search(r'"([^"]+)"', l)[1] + (" (disabled)" if "disabled" in l else "") for l in snap("-i").splitlines()
            if re.search(r"key=chat-thr\S+-(send|stop|queue|steer)\S*", l)]


def field():
    """What stands in the message field, "" if nothing."""
    m = re.search(r'value="([^"]*)" key=(?:chat-\S*-editor|home-editor|mobile-composer-input)', snap())
    return m[1] if m else ""


def put(text):
    """Clicks into the message field and types."""
    hit(r"key=(chat-\S*-editor|home-editor|mobile-composer-input)")
    time.sleep(0.2)
    key("ctrl+a", "BackSpace")
    typ(text)
    time.sleep(0.4)


def texts():
    return re.findall(r'\[(?:text|button)\] "([^"]*)"', chat().split("[textField]")[0])


def got():
    """The messages that the agent got, oldest first."""
    import json
    return [json.loads(l) for l in LOG.read_text().splitlines() if '"type":"user"' in l]


def start_phone(port=0):
    """Starts the hub without a window and the phone app beside it, and pairs them, through a Wire at port if given."""
    import json
    if not any(f"daemon --data-dir {DATA}" in l for l in sh("ps", "-eo", "args").splitlines()):
        with open(RUN / "daemon.log", "a") as f:
            subprocess.Popen([NOVA, "daemon", "--data-dir", str(DATA)], env=ENV, stdin=subprocess.DEVNULL, stdout=f, stderr=f, start_new_session=True)
        time.sleep(3)
    pair = json.loads(sh(NOVA, "pair", "--data-dir", DATA, "--json"))
    SOCK.unlink(missing_ok=True)
    (RUN / "rt2").mkdir(mode=0o700, exist_ok=True)
    (RUN / "phone").mkdir(exist_ok=True)
    wire = port and Wire(port, int(pair["localAddress"].rsplit(":", 1)[1]))
    env = ENV | {"NOVA_HUB_URL": f"http://127.0.0.1:{port}" if port else pair["localAddress"], "NOVA_HUB_PAIR": pair["code"], "XDG_RUNTIME_DIR": str(RUN / "rt2")}
    with open(RUN / "phone.log", "a") as f:
        subprocess.Popen([PHONEBIN, str(RUN / "phone")], env=env, stdin=subprocess.DEVNULL, stdout=f, stderr=f, start_new_session=True)
    time.sleep(3)
    ui("open", "--socket", SOCK)
    tap('"Connect"')
    time.sleep(2)
    return wire


def tap(pattern, wait=0.5):
    hit(pattern)
    time.sleep(wait)


def menu(title, item):
    """Chooses an item of the menu of a thread's row."""
    x, y, w, h = bounds(rf'"{re.escape(title)}" .*key=trow')
    click(int(x + 60), int(y + 12), 3)
    time.sleep(0.5)
    tap(rf'menuItem\] "{item}')


def header():
    """The title over the open chat."""
    m = re.search(r'"([^"]*)" key=chat-hdr-thr', snap())
    return m[1] if m else ""


def hub_pids():
    """The processes of this run's hub."""
    return [int(l.split()[0]) for l in sh("ps", "-eo", "pid,args").splitlines() if f"daemon --data-dir {DATA}" in l]


class Wire:
    """A connection to the hub that can be cut: forwards port to the hub's."""

    def __init__(self, port, to):
        import socket, threading
        self.up, self.open = True, []
        srv = socket.create_server(("127.0.0.1", port), reuse_port=False)

        def pipe(a, b):
            try:
                while data := a.recv(65536):
                    b.sendall(data)
            except OSError:
                pass
            for s in (a, b):
                try:
                    s.shutdown(socket.SHUT_RDWR)
                except OSError:
                    pass

        def serve():
            while True:
                a, _ = srv.accept()
                if not self.up:
                    a.close()
                    continue
                b = socket.create_connection(("127.0.0.1", to))
                self.open += [a, b]
                for x, y in ((a, b), (b, a)):
                    threading.Thread(target=pipe, args=(x, y), daemon=True).start()

        threading.Thread(target=serve, daemon=True).start()

    def cut(self):
        self.up = False
        for s in self.open:
            try:
                s.shutdown(2)
            except OSError:
                pass
        self.open = []

    def mend(self):
        self.up = True

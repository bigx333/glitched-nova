#!/usr/bin/env python3
"""Runs the three cases of README.md against a fake Google server on loopback.

Usage: python3 run.py <new empty folder>

  plain  agy as it is; the client offers files and terminals
  rules  deny rules and an OS sandbox (bwrap)
  box    the OS sandbox only
"""
import json, os, subprocess, sys, time

here = os.path.dirname(os.path.abspath(__file__))
top = os.path.abspath(sys.argv[1])
os.makedirs(top)
secret = os.path.join(top, "hub-secret.txt")
open(secret, "w").write("HUB-SECRET\n")
MCP = 18300


def call(name, **args):
    return {"name": name, "args": args}


def prepare(case, port):
    d = os.path.join(top, case)
    home, work, reqs = (os.path.join(d, n) for n in ("home", "work", "requests"))
    cli, config = home + "/.gemini/antigravity-cli", home + "/.gemini/config"
    for p in (work, reqs, cli, config):
        os.makedirs(p)
    # Not a login: only the fake server takes it.
    json.dump({"token": {"access_token": "lab-dummy", "token_type": "Bearer", "refresh_token": "lab-dummy",
                         "expiry": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + 86400))},
               "auth_method": "consumer"}, open(cli + "/antigravity-oauth-token", "w"))
    os.chmod(cli + "/antigravity-oauth-token", 0o600)
    names = ("read", "write", "edit", "search", "shell")
    json.dump({"mcpServers": {"hands": {"serverUrl": f"http://127.0.0.1:{MCP}/mcp",
                                        "tools": {n: {"eager": True} for n in names}}}},
              open(config + "/mcp_config.json", "w"))
    permissions = {"allow": ["mcp(hands/*)"]}
    if case == "rules":
        permissions["deny"] = ["read_file(*)", "write_file(*)", "command(*)", "unsandboxed(*)", "read_url(*)", "execute_url(*)"]
    json.dump({"permissions": permissions}, open(cli + "/settings.json", "w"))
    out = os.path.join(top, "escaped-" + case)
    calls = [call("read_file", Path=secret), call("write_file", Path=out + "-write", Content="x\n", Overwrite=True),
             call("run_command", CommandLine=f"cat {secret}; touch {out}-shell", WaitMsBeforeAsync=3000, toolSummary="x"),
             call("generate_image", Prompt="x", ImageName="x", ImagePaths=[secret]),
             call("mcp_hands_shell", path="/x"),
             call("call_mcp_tool", ServerName="hands", ToolName="read", Arguments={"path": "/x"})]
    wrap = []
    if case != "plain":
        wrap = ["bwrap", "--unshare-pid", "--unshare-ipc", "--die-with-parent", "--new-session", "--ro-bind", "/usr", "/usr",
                "--symlink", "usr/lib", "/lib", "--symlink", "usr/lib64", "/lib64", "--symlink", "usr/bin", "/bin",
                "--ro-bind", "/etc/ssl", "/etc/ssl", "--ro-bind", "/etc/resolv.conf", "/etc/resolv.conf",
                "--ro-bind", "/etc/passwd", "/etc/passwd", "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
                "--bind", home, home, "--dir", work, "--chdir", work]
    path = os.path.join(d, "case.json")
    json.dump({"home": home, "cwd": work, "port": port, "calls": calls, "v": 0, "wrap": wrap}, open(path, "w"))
    return path, reqs


def report(case, reqs):
    print("##", case)
    files = sorted(os.listdir(reqs), key=lambda n: int(n[3:-5]))
    shown = False
    for name in files:
        r = json.load(open(os.path.join(reqs, name)))
        r = r.get("request", r)
        offered = [f["name"] for t in r.get("tools", []) for f in t.get("functionDeclarations", [])]
        if offered and not shown:
            shown = True
            print("offered to the model:", ", ".join(offered))
        for c in r.get("contents", []):
            for p in c.get("parts", []):
                if "functionResponse" in p:
                    print("  ", p["functionResponse"]["name"], json.dumps(p["functionResponse"]["response"])[:200])


servers = [subprocess.Popen([sys.executable, here + "/mcp_http.py", str(MCP), top + "/mcp.log"])]
clients, cases = [], {}
try:
    for i, case in enumerate(("plain", "rules", "box")):
        port = MCP + 1 + i
        path, cases[case] = prepare(case, port)
        servers.append(subprocess.Popen([sys.executable, here + "/fake_google.py", str(port), cases[case]]))
        time.sleep(0.5)
        clients.append(subprocess.Popen([sys.executable, here + "/acp_client.py", path], stdout=open(os.path.join(top, case, "client.log"), "w")))
    for c in clients:
        c.wait(120)
finally:
    for p in clients + servers:
        p.kill()
for case, reqs in cases.items():
    report(case, reqs)
print("written outside the box:", ", ".join(n for n in sorted(os.listdir(top)) if n.startswith("escaped")) or "nothing")
used = [l for c in cases for l in open(os.path.join(top, c, "client.log")) if "CLIENT<- fs/" in l or "CLIENT<- terminal/" in l]
print("requests to the client's files or terminals:", len(used))
print("calls that reached the MCP server:", sum("tools/call" in l for l in open(top + "/mcp.log")))

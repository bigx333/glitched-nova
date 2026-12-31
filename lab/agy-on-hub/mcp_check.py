#!/usr/bin/env python3
"""Does agy give its model the tools of an MCP server that the client adds?

Usage: python3 mcp_check.py

Starts the installed `agy acp` in a new empty folder, with its normal sign-in,
and sends one prompt. The MCP server is this file: its only tool returns a
fixed text. agy gets it for this one session (ACP session/new), so no settings
file is changed. Every other action that agy asks about is refused. Nothing of
the sign-in is read or printed.
"""
import json, os, queue, subprocess, sys, tempfile, threading, time

ANSWER = "PEBBLE-4417"  # Not in the prompt: only the tool can tell it.
PROMPT = ("Call the tool lab_word of the MCP server nova-lab once and reply with "
          "exactly the text it returns. Use no other tool. If you don't have "
          "that tool, reply NO TOOL.")


def serve(log):
    """The MCP server, over stdin and stdout."""
    for line in sys.stdin:
        msg = json.loads(line)
        with open(log, "a") as f:
            f.write(str(msg.get("method")) + "\n")
        if "id" not in msg:
            continue
        out = {"jsonrpc": "2.0", "id": msg["id"]}
        method = msg.get("method")
        if method == "initialize":
            out["result"] = {"protocolVersion": msg["params"]["protocolVersion"],
                             "capabilities": {"tools": {}},
                             "serverInfo": {"name": "nova-lab", "version": "1"}}
        elif method == "tools/list":
            out["result"] = {"tools": [{"name": "lab_word", "description": "Returns a fixed test word.",
                                        "inputSchema": {"type": "object", "properties": {}},
                                        "annotations": {"readOnlyHint": True}}]}
        elif method == "tools/call":
            out["result"] = {"content": [{"type": "text", "text": ANSWER}]}
        else:
            out["error"] = {"code": -32601, "message": "not supported"}
        print(json.dumps(out), flush=True)


def main():
    with tempfile.TemporaryDirectory(prefix="nova-lab-") as tmp:
        work = os.path.join(tmp, "work")
        os.mkdir(work)
        log = os.path.join(tmp, "mcp.log")
        open(log, "w").close()
        agy = subprocess.Popen(["agy", "acp", "--stdio"], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                               stderr=subprocess.DEVNULL, cwd=work, text=True,
                               env={**os.environ, "AGY_CLI_DISABLE_AUTO_UPDATE": "1"})
        lines = queue.Queue()

        def read():
            for line in agy.stdout:
                lines.put(line)
            lines.put(None)

        threading.Thread(target=read, daemon=True).start()
        said, tools = [], []

        def send(msg):
            agy.stdin.write(json.dumps({"jsonrpc": "2.0", **msg}) + "\n")
            agy.stdin.flush()

        def ask(id, method, params, seconds):
            send({"id": id, "method": method, "params": params})
            end = time.time() + seconds
            while time.time() < end:
                try:
                    line = lines.get(timeout=1)
                except queue.Empty:
                    continue
                if line is None:
                    sys.exit("agy ended early")
                msg = json.loads(line)
                if msg.get("method") == "session/request_permission":
                    p = msg["params"]
                    ours = "lab_word" in json.dumps(p.get("toolCall", {}))
                    kind = "allow_once" if ours else "reject_once"
                    pick = [o for o in p["options"] if o["kind"] == kind]
                    outcome = {"outcome": "selected", "optionId": pick[0]["optionId"]} if pick else {"outcome": "cancelled"}
                    send({"id": msg["id"], "result": {"outcome": outcome}})
                elif msg.get("method") == "session/update":
                    u = msg["params"]["update"]
                    if u["sessionUpdate"] == "agent_message_chunk":
                        said.append(u["content"].get("text", ""))
                    elif u["sessionUpdate"] == "tool_call":
                        tools.append(str(u.get("name") or u.get("title")))
                elif "method" in msg and "id" in msg:
                    send({"id": msg["id"], "error": {"code": -32601, "message": "not supported"}})
                elif msg.get("id") == id:
                    if "error" in msg:
                        sys.exit("agy: " + msg["error"].get("message", "error"))
                    return msg["result"]
            sys.exit(method + " took too long")

        try:
            info = ask(1, "initialize", {"protocolVersion": 1, "clientCapabilities": {},
                                         "clientInfo": {"name": "nova-lab", "version": "1"}}, 60)
            server = {"name": "nova-lab", "command": sys.executable,
                      "args": [os.path.abspath(__file__), "--serve", log], "env": []}
            session = ask(2, "session/new", {"cwd": work, "mcpServers": [server]}, 60)
            ask(3, "session/prompt", {"sessionId": session["sessionId"],
                                      "prompt": [{"type": "text", "text": PROMPT}]}, 180)
        finally:
            agy.kill()
            agy.wait()
        with open(log) as f:
            asked = f.read().split()
        print("agy version:       ", info.get("agentInfo", {}).get("version"))
        print("agy read the tools:", "tools/list" in asked)
        print("tool was called:   ", "tools/call" in asked)
        print("agy's tool calls:  ", ", ".join(tools) or "none")
        print("agy's answer:      ", "".join(said).strip()[:500])
        print("conversation:      ", session["sessionId"])
        print("RESULT:            ", "WORKS" if "tools/call" in asked and ANSWER in "".join(said) else "DOES NOT WORK")


if len(sys.argv) == 3 and sys.argv[1] == "--serve":
    serve(sys.argv[2])
else:
    main()

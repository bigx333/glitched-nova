# `agy` on the hub, its hands on the sandbox (CAP-289)

The idea: `agy` runs on the hub with the hub's normal sign-in. Every file access and
command goes to the sandbox, through tools that Nova serves over MCP. No token is copied.

State on 2026-12-31: an experiment, stopped until the user decides about the sign-in.
Nothing here is part of Nova. Don't merge this branch.

Tested with `agy` 1.6.7 on Linux x86-64, a made-up token and a fake Google server on
loopback that makes the model call any tool. No real login was used.

## What the tests show

| Question | Answer |
|---|---|
| Does `agy` use the files and terminals that an ACP client offers? | No. `read_file`, `write_file` and `run_command` worked on the local disk, and the client got no request. |
| Do deny rules stop the built-in tools? | `read_file(*)`, `write_file(*)` and `command(*)` stopped each such call when it ran. The model still sees the tools. |
| Are deny rules enough? | No. `generate_image` still tried to open a local file that the rules forbid. |
| Does an OS sandbox hold? | On Linux, for files and commands: with `bwrap` and no deny rules, the model couldn't read a file outside its folders or write one there. Its shell command did run, inside the sandbox. |

## What is not proven

- **That the model gets the MCP tools.** `agy` connected to the test server and fetched its
  tools, but didn't offer them to the model, neither from `mcp_config.json` nor from ACP's
  `session/new`. Its docs say that it does. The fake server may lack something that Google's
  sends. The test below answers this.
- How well `agy` works with only such tools.
- `edit_file`: it didn't ask the client either, but the test edit failed.
- `list_dir`, `grep_search` and `invoke_subagent`: not available in the lab.
- An agent without tools: `agy agents` lists it, but `agy acp --agent` answers "not found,
  falling back to default". The reason is unknown.
- The network: the sandbox shares the hub's, so services on the hub can be reached from it.
- macOS: nothing was tested there. Whether the sign-in in the Keychain works inside
  `sandbox-exec` is unknown.
- A connection that drops in a turn, speed, project instructions and skills, and what Nova
  would have to change: not looked at.

## The test with a real sign-in

It takes about a minute and uses one short prompt of the plan. Run it on the machine of the
hub, as the user that `agy` is signed in for. It needs `agy` and `python3`.

1. Copy `mcp_check.py` to that machine and read it. It is one file and needs nothing else.
2. Run `python3 mcp_check.py`.
3. Send back what it prints. It holds no token.

The last line says `RESULT: WORKS` if the model called the test tool and repeated its word.
Otherwise it says `DOES NOT WORK`, and the lines above say how far it got. If it prints
"agy: Authentication required", `agy` isn't signed in for that user.

What it does: it starts `agy acp` in a new empty folder and adds an MCP server for that one
session. The server is the same file, and its only tool returns a fixed text. If `agy` asks to
do anything else, the script refuses. `agy` runs with the user's own settings, so what those
allow without asking stays allowed. The script doesn't read the sign-in. As always, `agy` may
renew it itself.

To remove it:

1. Delete `mcp_check.py`. Its temporary folder is already gone.
2. `rm ~/.gemini/antigravity-cli/mcp/nova-lab/lab_word.json` and
   `rmdir ~/.gemini/antigravity-cli/mcp/nova-lab`: `agy` keeps a description of the tool there.
3. The conversation stays in `agy`'s list. To delete it, open the conversation picker with
   `/resume`, select it, and press F4 and Enter. The script prints its ID. A log also stays in
   `~/.gemini/antigravity-cli/log`.

Tried with the made-up token: the script ran to the end, `settings.json`, `mcp_config.json`
and the token file were unchanged, and step 2 worked. It printed `DOES NOT WORK`, as expected
from the result above. Not tried: the `WORKS` case, step 3, and macOS.

## Running the lab again

`python3 run.py <new folder>` needs Linux, `bwrap` and `agy`, and takes less than a minute.
It uses the loopback ports 18300 to 18303 and writes only to the new folder.

- `fake_google.py`: the fake server. A prompt `CALL {"name": …, "args": …}` makes the model
  call that tool once.
- `acp_client.py`: offers files and terminals, approves everything and logs what `agy` asks.
- `mcp_http.py`: the MCP server with five tools that only answer with text.

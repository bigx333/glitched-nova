# Check of the standard behavior

All rows of `docs/standard-behavior.md` (commit `91e727fc`, branch `wip/standard-behavior`), tried in the running app on 2026-12-31. The groups CHAT and LIST and the phone ran on main at `a301eacd`, the others on `beeb07fd`, a few hours older.

| Group | Works | Different | Missing | Not checked |
| --- | --- | --- | --- | --- |
| CHAT | 21 | 11 | 3 | 0 |
| COMP | 16 | 8 | 4 | 0 |
| PERM | 10 | 6 | 2 | 0 |
| LIST | 4 | 3 | 2 | 0 |
| NEW | 4 | 1 | 0 | 0 |
| DIFF | 2 | 3 | 0 | 0 |
| BACK | 5 | 2 | 0 | 0 |
| CONN | 2 | 3 | 0 | 1 |
| SET | 3 | 1 | 0 | 0 |
| PHONE | 2 | 1 | 0 | 2 |
| All 122 | 69 | 39 | 11 | 3 |

PHONE counts the phone; all other groups count the desktop.

## What changed since the first run

The first run, on `9140266e` the same day, had only the 80 rows of CHAT, COMP and PERM: 36 worked, 30 were different, 14 were missing.

- **Better**: CHAT-19 to CHAT-23 (to-do list and compaction), COMP-03 and COMP-04 (drafts), COMP-20 to COMP-22 (lists with the keyboard, Up for the last message).
- **Worse**: nothing seen.
- Not every old row was tried again. The scripts repeat 59 of them, and CHAT-21 and CHAT-22 were repeated by hand. The group `scroll` (CHAT-01 to 05, 07 and 31) last ran on `beeb07fd`. The rest stands as in the first run: CHAT-06, 11, 15, 16, 28, 29 and 30, COMP-02, 08, 12, 16, 17, 18, 26 and 27, PERM-13, 14, 15 and 17.

CAP-305 to CAP-308 cover the order and display of a turn, the reading position, the composer's keys, and plans and answers. #677 brings LIST-04 and LIST-06.

## How it was checked

- **Desktop**: the real window on a Linux VM, with real key presses and mouse clicks, its own data folder and its own hub. Some things can differ on a Mac, above all keyboard focus.
- **Agent**: a scripted stand-in for the Claude Code CLI, so that rare states (overload, usage limit, compaction) can be shown at will. CHAT-10, CHAT-19, CHAT-21, COMP-14, PERM-12, PERM-14, PERM-16 and PERM-17 were also tried with the real Claude Code. Codex and Antigravity weren't tried. The groups LIST to SET and PHONE were tried only with the stand-in.
- **Phone**: the phone's real interface in a 390 × 844 window, connected to the same hub. That isn't a phone: touch gestures, the on-screen keyboard and suspending the app can't be tried this way.
- **GitHub**: a stand-in for `gh` with one made-up pull request. Notifications went to a stand-in for the system's notification service.
- Results come from the running app. The code was only read to find the setting of COMP-16, how the phone queues (COMP-10) and saves drafts (COMP-04), and to confirm that nothing handles retries (CHAT-27).
- To repeat it, see `scripts/standard-check/README.md`.

## Results

| ID | Desktop | What happens | Phone | Work under way |
| --- | --- | --- | --- | --- |
| CHAT-01 | works | Opens at the end. | works |  |
| CHAT-02 | different | Comes back at the end of the chat, not at the message you were reading. | same as desktop |  |
| CHAT-03 | works | Follows the text. | works |  |
| CHAT-04 | works | The paragraph being read doesn't move by a pixel, also as the reply ends. | works |  |
| CHAT-05 | works | "Jump to latest". | works |  |
| CHAT-06 | works | Within 0.3 s, also with a hub that doesn't answer. | not checked |  |
| CHAT-07 | different | Your message appears at the bottom, and each new line of the reply pushes it up until it is out of view. | same as desktop |  |
| CHAT-08 | works | "Thinking…" at once. | works |  |
| CHAT-09 | different | "Thinking…" stays under the text the whole time that it streams. | same as desktop |  |
| CHAT-10 | different | All tool calls of a turn stand in one line at the top, all thoughts in one block below it, and then all texts joined together. So "I look at the files", the command and "Now I read the cart" lose their order. Confirmed with the real agent. | same as desktop |  |
| CHAT-11 | different | Only the word "Thinking" stands there, with no first lines. A click opens all thoughts of the turn at once. | same as desktop |  |
| CHAT-12 | missing | There is no time beside "Thinking…". | same as desktop |  |
| CHAT-13 | different | Tools fold into one line, but its time is that of the tools, not of the whole turn. The texts between the tools stay open. | same as desktop |  |
| CHAT-14 | different | Built-in tools show their command or path, but "Read" shows a long absolute path that is cut before the file's name. MCP tools show their internal name and raw input. | same as desktop | CAP-283 |
| CHAT-15 | different | Fine for built-in tools. An MCP result is shown as raw JSON. | not checked | CAP-283 |
| CHAT-16 | works | One group per turn. Its summary is only a count. | works |  |
| CHAT-17 | works | Marked as failed. The error text stands there twice. | works |  |
| CHAT-18 | works | A card opens the diff beside the chat. | works |  |
| CHAT-19 | works | Better. The agent's own list, with its count: "To-dos 1/5" at the composer. | works, the bar is at the top |  |
| CHAT-20 | works | Better. Nothing at the composer. The panel says "The agent has no to-dos now". | works |  |
| CHAT-21 | works | Better. Nothing says "active" after a stop. | works |  |
| CHAT-22 | works | Better. "Compacting…". | not checked |  |
| CHAT-23 | works | Better. "Context compacted · 180K → 21K tokens". | works |  |
| CHAT-24 | different | Text and results stay, but a command that you stopped is marked "failed" in red. | same as desktop |  |
| CHAT-25 | works | One "Stopped", also after a restart. A second stop wasn't tried. | works |  |
| CHAT-26 | works | Red, with the reason. It stands there twice: in the chat and above the composer. | works |  |
| CHAT-27 | missing | "Thinking…" for as long as the provider is overloaded, with no word about it. | same as desktop |  |
| CHAT-28 | works | Names the limit and the time. | works |  |
| CHAT-29 | different | Nova always continues by itself, about 90 s after the reset. It says so, but this chat's resume can't be cancelled there; there is one switch for all chats in Settings > General. | not checked |  |
| CHAT-30 | works | Tried with 70 turns. | not checked |  |
| CHAT-31 | works | No changed pixels in finished text. | not checked |  |
| CHAT-32 | works |  | the button is there, copying wasn't tried |  |
| CHAT-33 | different | Copies the whole reply without tools, but the button also shows while the reply is still being written. | not checked |  |
| CHAT-34 | works | For links and paths in code style. A bare path such as src/cart.js:2 isn't a link. | not checked |  |
| CHAT-35 | missing | Ctrl+F does nothing. | not checked |  |
| COMP-01 | missing | The cursor isn't in the field after opening a chat, after Ctrl+N or after sending from the start page. | not checked | CAP-292 |
| COMP-02 | different | Not after you answer a question. | not checked | CAP-292 |
| COMP-03 | works | Better. Each chat keeps its own draft. | works |  |
| COMP-04 | works | Better. The draft is there after quitting and starting again. | not checked again; the code saves it when the system suspends the app, which can't be tried here |  |
| COMP-05 | different | Enter and Shift+Enter work. There is no setting to swap them. | not checked |  |
| COMP-06 | works |  | not checked |  |
| COMP-07 | works |  | works |  |
| COMP-08 | works | Within 0.3 s. | works |  |
| COMP-09 | works | Only while the cursor is in the field, see COMP-01. | not applicable |  |
| COMP-10 | works | "Queued follow-ups" at the composer. | works with a queue made on the desktop; queueing needs a long press, which a mouse can't do here |  |
| COMP-11 | different | "Send now" and "Cancel" are there, editing isn't. | same as desktop | CAP-282/284 |
| COMP-12 | missing | A queued message can't be edited. | not checked | CAP-282/284 |
| COMP-13 | works |  | not checked |  |
| COMP-14 | different | The queue stays, but it says "Runs next when current turn settles" although nothing runs. "Send now" on the first starts it again. With the real agent, a steered message that was still waiting then stands in the chat as if sent and in the queue too. | not checked | CAP-282/284 |
| COMP-15 | works |  | works |  |
| COMP-16 | different | The setting works (Settings > Models & providers). No key does the other one, only a button. Ctrl+Enter sends and then jumps to the next chat that needs you. | not checked |  |
| COMP-17 | works | Pasting an image. Dropping a file wasn't tried. | works |  |
| COMP-18 | different | The message doesn't go without the file, but it also doesn't go by itself when the upload is done: a notice says so, and you have to send again. | not checked |  |
| COMP-19 | missing | 3,000 pasted lines go into the field, and then stand in the chat in full. The agent gets all of it. | not checked |  |
| COMP-20 | works | Better. Arrows, Enter and Tab pick from the list. | a tap picks |  |
| COMP-21 | works | Better. Enter picks from the list. | a tap picks; plain text too |  |
| COMP-22 | works | Better. Up brings back the last message. | not applicable |  |
| COMP-23 | works |  | not checked |  |
| COMP-24 | missing | No search. What you type goes into the message field, and Enter sends it. | no search | CAP-280/281 (phone only) |
| COMP-25 | different | The effort is beside the model, but also for a model that the agent reports without effort levels. | not checked |  |
| COMP-26 | works | "Not sent, or no answer came", with "Send again" and "Discard". | not checked |  |
| COMP-27 | different | Edited in its place in the chat. The older version stays reachable. The cursor isn't in the field, and it doesn't ask about files. | not checked |  |
| COMP-28 | works | One group "Queued follow-ups (2)", one short row each, "Send now" and "Cancel" always visible. But a message sent into the running turn waits in another place: in the chat, with a small clock. | works, with the same two places |  |
| PERM-01 | works |  | works |  |
| PERM-02 | works |  | works |  |
| PERM-03 | works |  | not checked |  |
| PERM-04 | works | "Always allow". | the button is there, not tried |  |
| PERM-05 | different | There is no place for a reason. The agent only hears "Denied by user". | same as desktop | CAP-295 |
| PERM-06 | different | Enter does nothing. Escape stops the whole turn instead of denying. Ctrl+Enter allows. | not applicable | CAP-295 |
| PERM-07 | works |  | works |  |
| PERM-08 | different | Number and letter keys choose and Enter goes on; the cards show letters only. The arrow keys do nothing. | not applicable |  |
| PERM-09 | works | With arrows. The title of the first question stays above all of them. | works, same title |  |
| PERM-10 | works | As long as you stay in the chat, see COMP-03. | works |  |
| PERM-11 | different | The question is there, but starts again at the first one with nothing chosen. | works |  |
| PERM-12 | missing | Only "1 tool action" shows. Question and answer are inside it as raw JSON. Confirmed with the real agent. | same as desktop |  |
| PERM-13 | works |  | works; the current mode's name is cut ("Ask for a") |  |
| PERM-14 | works | With the real agent. | not checked |  |
| PERM-15 | different | "Plan mode" stands beside the chat's title, not at the composer. On the start page nothing shows it. Only /plan turns it on, not the access picker. | works |  |
| PERM-16 | missing | The card says "Claude wants to exit plan mode and start implementing" and doesn't show the plan. "View diff" on the plan's file says "This file isn't among this thread's changes", so you can't read what you approve. Confirmed with the real agent. | same as desktop |  |
| PERM-17 | different | The work starts, but the chat stays marked as "Plan mode". | same as desktop |  |
| PERM-18 | works | Approvals and questions. | not checked |  |
| LIST-01 | works | New since #672. | works | CAP-279 |
| LIST-02 | works | The row says so in place, but also moves to the group "Working". | not checked | CAP-279 |
| LIST-03 | works | "Approve plan", "Allow Bash", the question's header, or "Failed". | "Approve plan" seen, the others not checked | CAP-279 |
| LIST-04 | missing | The start of your message stays the title. Works with #677. | same as desktop |  |
| LIST-05 | works | With "Rename…" in the row's menu. A double click does nothing. | not checked |  |
| LIST-06 | missing | Opens a new thread. Works with #677. | not checked |  |
| LIST-07 | different | Rows move under the mouse: a click on one thread opened another one, in all three runs of the script. | not checked |  |
| LIST-08 | different | "New thread: <your text>" is chosen first, so Enter goes to the start page. The matching thread stands out of sight at the bottom of "40 results". | different: the search only looks in the open tab. It says "No matching threads" for a thread that is working, beside "Working 1" |  |
| LIST-09 | different | "No threads yet" and "Get started 0 of 3" while the list of the hub hasn't come. | not checked |  |
| NEW-01 | different | The page and project are right, but the cursor isn't in the field. What you type goes nowhere, and a space can press a row of the sidebar. | same: the field isn't focused |  |
| NEW-02 | works | New since #669. | works |  |
| NEW-03 | works | But it says "on this Mac" for a hub on Linux. | works |  |
| NEW-04 | works | All worktrees stand in one long list without a search. | the button is there, choosing wasn't tried |  |
| NEW-05 | works | The worktree and its files stay. The delete dialog doesn't say so. | not checked |  |
| DIFF-01 | different | Right after the first turn. After the next turn without changes, even a plain question, the count is gone at the composer, in the row and in the overview, although the files are still uncommitted. The turn's card has no numbers. | same as desktop | CAP-294 |
| DIFF-02 | works |  | the comment field and "Add to chat" are there; sending wasn't tried |  |
| DIFF-03 | different | Pushing is separate, but you can't choose files: everything is committed. Commit, push and pull request are icons without text. | not checked |  |
| DIFF-04 | works | In the thread's overview, refreshed each minute. An open page of the pull request still said "open" 75 to 90 s after the merge, and the row in the sidebar shows no pull request. | not checked | CAP-299 |
| DIFF-05 | different | The failed check is named only on the pull request's page, not in the thread. No single action hands it to the agent. | not checked | CAP-299 |
| BACK-01 | different | Each subagent has a row, but no transcript to open. Its texts and tools stand among the agent's own. "Cancel" on a row stops the whole run. | same as desktop |  |
| BACK-02 | different | Only "Waiting for background work" with Stop: no name, no list. | not checked |  |
| BACK-03 | works |  | not checked |  |
| BACK-04 | works | The text is the start of the reply, not its end. | see PHONE-05 | CAP-298 |
| BACK-05 | works |  | see PHONE-05 | CAP-298 |
| BACK-06 | works |  | see PHONE-05 | CAP-298 |
| BACK-07 | works |  | see PHONE-05 | CAP-298 |
| CONN-01 | works | Within 1 s when the line is cut; messages and draft stay. A hub that hangs still shows a green dot after 30 s. | different: the Inbox says "Reconnecting to hub…", but an open chat says nothing, not even after 15 s |  |
| CONN-02 | different | "Not sent, or no answer came", with "Send again" and "Discard". It doesn't go out by itself after the return. | same as desktop |  |
| CONN-03 | different | The reply stays, but says only "Stopped", as if you had stopped it, and doesn't go on. A thread that waited for your answer loses "Needs you" without a word. | not checked | CAP-293 |
| CONN-04 | different | In order, and nothing goes out. But it says "Runs next when current turn settles" instead of that it is paused. | not checked | CAP-293 |
| CONN-05 | works | Asks: quit and stop, keep running in the background, or cancel. | not applicable |  |
| CONN-06 | not checked | "Keep awake while running" is there. Whether a Mac stays awake can't be tried on Linux; the code does nothing on other systems. | not applicable |  |
| SET-01 | different | The meter is there, but the hover says only "Context window usage", no numbers. | works: a tap shows "900 / 200K" and more |  |
| SET-02 | works | The ring at the foot of the sidebar. Its tooltip says "46% left", the window behind it "54%" used. | different: only under More > Settings | CAP-285 |
| SET-03 | works |  | not checked | CAP-285 |
| SET-04 | works |  | not checked | CAP-285 |

The PHONE rows only exist there:

| ID | Phone | What happens |
| --- | --- | --- |
| PHONE-01 | not checked | Needs the real on-screen keyboard. |
| PHONE-02 | different | Works on a phone. At 1024 points wide, the chat still fills the whole width and the list isn't beside it. |
| PHONE-03 | works | For what was tried: settling, snoozing, copying and line comments have visible buttons. Not every hover action was compared. |
| PHONE-04 | works | For threads opened since the app started. One that wasn't opened yet shows "Loading messages…" for as long as the connection is away. Not tried after a restart of the app without a connection. |
| PHONE-05 | not checked | Needs a real phone and push notifications. |

## Seen on the way

- When the agent sets its to-do list, Nova asks for permission first, under the name `mcp__nova__todos_set`.
- The start page says "on this Mac" for a hub on Linux.
- The description of Settings > General names "submit behavior", and that of Settings > Threads "automatic title generation". Neither has a setting there.
- While nothing happens, the times in the sidebar stand still: a row says "now" while its chat says 2 minutes.
- On the phone, the page of a diff marks "More" in the tab bar.

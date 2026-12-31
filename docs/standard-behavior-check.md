# Check of the standard behavior

The rows CHAT, COMP and PERM of `docs/standard-behavior.md` (commit `e00ef717`, branch `wip/standard-behavior`), tried in the running app on `9140266e` on 2026-12-31.

| Group | Works | Different | Missing |
| --- | --- | --- | --- |
| CHAT | 16 | 14 | 5 |
| COMP | 10 | 10 | 7 |
| PERM | 10 | 6 | 2 |
| All 80 | 36 | 30 | 14 |

Of the 44 rows that don't work, 16 belong to work under way and 28 don't.

## How it was checked

- **Desktop**: the real window on a Linux VM, with real key presses and mouse clicks, its own data folder and its own hub. Some things can differ on a Mac, above all keyboard focus.
- **Agent**: a scripted stand-in for the Claude Code CLI, so that rare states (overload, usage limit, compaction) can be shown at will. CHAT-10, CHAT-19, CHAT-21, COMP-14, PERM-12, PERM-14, PERM-16 and PERM-17 were also tried with the real Claude Code. Codex and Antigravity weren't tried.
- **Phone**: the phone's real interface in a 390 × 844 window, connected to the same hub. That isn't a phone: touch gestures, the on-screen keyboard and suspending the app can't be tried this way.
- Results come from the running app. The code was only read to find the setting of COMP-16, how the phone queues (COMP-10) and saves drafts (COMP-04), and to confirm that nothing handles retries (CHAT-27).
- To repeat it, see `scripts/standard-check/README.md`.

## Results

| ID | Desktop | What happens | Phone | Work under way |
| --- | --- | --- | --- | --- |
| CHAT-01 | works | Opens at the end. | works |  |
| CHAT-02 | different | Comes back at the end of the chat, not at the message you were reading. | not checked |  |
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
| CHAT-18 | works | A card opens the diff beside the chat. | the card is there, opening it wasn't tried |  |
| CHAT-19 | different | Shown only in the side panel, with "0/3" and "active", and only when the agent uses Nova's own to-do tool. The agent's built-in list isn't shown. | not checked | CAP-286/288 |
| CHAT-20 | different | The side panel says "No todos tracked for this thread yet." | not checked | CAP-286/288 |
| CHAT-21 | different | The current item still says "active" after a stop. | not checked | CAP-286/288 |
| CHAT-22 | missing | "Thinking…" also during a compaction. | not checked | CAP-296 |
| CHAT-23 | missing | No line in the chat. | same as desktop | CAP-296 |
| CHAT-24 | different | Text and results stay, but a command that you stopped is marked "failed" in red. | same as desktop |  |
| CHAT-25 | works | One "Stopped", also after a restart. A second stop wasn't tried. | works |  |
| CHAT-26 | works | Red, with the reason. It stands there twice: in the chat and above the composer. | works |  |
| CHAT-27 | missing | "Thinking…" for as long as the provider is overloaded, with no word about it. | not checked |  |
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
| COMP-03 | missing | The draft is gone after a visit to another chat. The other chat doesn't show it. | works | CAP-292 |
| COMP-04 | missing | The draft is gone. | gone after closing the window; the code saves it when the system suspends the app, which can't be tried here | CAP-292 |
| COMP-05 | different | Enter and Shift+Enter work. There is no setting to swap them. | not checked |  |
| COMP-06 | works |  | not checked |  |
| COMP-07 | works |  | works |  |
| COMP-08 | works | Within 0.3 s. | works |  |
| COMP-09 | works | Only while the cursor is in the field, see COMP-01. | not applicable |  |
| COMP-10 | works | "Queued follow-ups" at the composer. | not checked: queueing needs a long press on Send, which a mouse can't do here |  |
| COMP-11 | different | "Send now" and "Cancel" are there, editing isn't. | not checked | CAP-282/284 |
| COMP-12 | missing | A queued message can't be edited. | not checked | CAP-282/284 |
| COMP-13 | works |  | not checked |  |
| COMP-14 | different | The queue stays, but it says "Runs next when current turn settles" although nothing runs. "Send now" on the first starts it again. With the real agent, a steered message that was still waiting then stands in the chat as if sent and in the queue too. | not checked | CAP-282/284 |
| COMP-15 | works |  | works |  |
| COMP-16 | different | The setting works (Settings > Models & providers). No key does the other one, only a button. Ctrl+Enter sends and then jumps to the next chat that needs you. | not checked |  |
| COMP-17 | works | Pasting an image. Dropping a file wasn't tried. | works |  |
| COMP-18 | different | The message doesn't go without the file, but it also doesn't go by itself when the upload is done: a notice says so, and you have to send again. | not checked |  |
| COMP-19 | missing | 3,000 pasted lines go into the field, and then stand in the chat in full. The agent gets all of it. | not checked |  |
| COMP-20 | different | The list opens and narrows, and a mouse click picks. Arrows, Enter and Tab don't reach it: Enter sends the unfinished "/pla" to the agent. | a tap picks |  |
| COMP-21 | different | As COMP-20: Enter sends "look at @cart". A pick with the mouse stands in the text as plain text, not as a chip. | a tap picks; plain text too |  |
| COMP-22 | missing | Nothing happens. | not applicable |  |
| COMP-23 | works |  | not checked |  |
| COMP-24 | missing | No search. What you type goes into the message field, and Enter sends it. | no search | CAP-280/281 (phone only) |
| COMP-25 | different | The effort is beside the model, but also for a model that the agent reports without effort levels. | not checked |  |
| COMP-26 | works | "Not sent, or no answer came", with "Send again" and "Discard". | not checked |  |
| COMP-27 | different | Edited in its place in the chat. The older version stays reachable. The cursor isn't in the field, and it doesn't ask about files. | not checked |  |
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

## Seen on the way

- When the agent sets its to-do list, Nova asks for permission first, under the name `mcp__nova__todos_set`.
- The start page says "on this Mac" for a hub on Linux.
- The description of Settings > General names "submit behavior", and that of Settings > Threads "automatic title generation". Neither has a setting there.

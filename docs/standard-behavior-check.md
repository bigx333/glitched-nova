# Check of the standard behavior

The rows of `docs/standard-behavior.md` (commit `91e727fc`, branch `wip/standard-behavior`), tried in the running app. The second run is of 2026-12-31 on main at `3b07ff30`; the groups `list` and `restart` ran on `75d8056e`, a little older. #710 and #717 came to main after it and aren't in it. CHAT-09, CHAT-10, CHAT-12, CHAT-13, CHAT-17 and CHAT-27 were tried again later that day on main at `3a7fc35e`, with #739, on the desktop and the phone.

| Group | Works | Different | Missing | Not checked |
| --- | --- | --- | --- | --- |
| CHAT | 25 | 8 | 2 | 0 |
| COMP | 23 | 4 | 1 | 0 |
| PERM | 16 | 2 | 0 | 0 |
| LIST | 9 | 0 | 0 | 0 |
| NEW | 5 | 0 | 0 | 0 |
| DIFF | 3 | 2 | 0 | 0 |
| BACK | 5 | 2 | 0 | 0 |
| CONN | 4 | 1 | 0 | 1 |
| SET | 3 | 1 | 0 | 0 |
| PHONE | 2 | 1 | 0 | 2 |
| All 122 | 95 | 21 | 3 | 3 |

PHONE counts the phone; all other groups count the desktop. 53 rows that worked before were tried again and still work. The other rows that worked weren't tried again and keep their old result. 9 rows were being built, were left out, and keep their old result too: CHAT-11, CHAT-14, CHAT-15, CHAT-24, CHAT-29, CHAT-33, BACK-01, BACK-02, COMP-27. CHAT-12, CHAT-13 and CHAT-27 were tried and are still being built.

The run before, on `a301eacd` and `beeb07fd`:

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

## What changed since the run before

- **Works now** (26): CHAT-07, CHAT-09, CHAT-10, CHAT-35, COMP-01, COMP-05, COMP-16, COMP-18, COMP-19, COMP-24, COMP-25, PERM-08, PERM-11, PERM-12, PERM-15, PERM-16, PERM-17, LIST-04, LIST-06, LIST-07, LIST-08, LIST-09, NEW-01, DIFF-01, CONN-02, CONN-03.
- **Got worse**: on the phone, a plan stands there twice (PERM-16, since #693). CONN-04 changed: the queue now goes out by itself after a restart (since #695).
- **Still doesn't work, or only in part**, without the rows being built:

| ID | Expected | What happens | Kind |
| --- | --- | --- | --- |
| CHAT-02 | Back at the message you were reading | At the end, if you scrolled up only a little in a chat whose reply is still being written | bug |
| COMP-02 | The cursor is back in the field after an answer | Not after answering with the mouse; typing goes nowhere | bug |
| COMP-14 | After Stop, the queue says that it is paused | It says that it runs next, though nothing runs. Phone too | bug, only the text |
| PERM-16, phone | One plan | Two, if the chat is open as the plan comes. Both can be tapped | bug |
| COMP-11 | Edit, remove, send now | No edit. Phone too | missing part |
| COMP-12 | A draft comes back after you edit a queued message | There is no edit, so it can't be tried | missing part |
| PERM-05 | The agent gets your reason for a denial | It hears "Denied by user". Phone too | missing part |
| DIFF-03 | You choose the files of a commit | Everything is committed | missing part |
| DIFF-05 | The failed check is named, and one action hands it to the agent | Named only on the pull request's page; no such action | missing part |
| PERM-06 | A key approves, Escape denies | Ctrl+Enter approves, but Escape stops the whole turn | difference that can surprise |
| CONN-04 | After a restart the queue is paused until you resume | It goes out by itself, in order, after the turn that goes on | small difference, a decision |
| SET-01 | No made-up value before the first report | An estimate that looks like a real value | small difference |
| NEW-01, phone | The cursor is in the field | It isn't | small difference |
| SET-02, phone | The limits are visible without the settings | Only under More > Settings | small difference |
| PHONE-02 | The list stays beside the chat on a tablet | The chat fills the width at 1024 points | missing part |

Not checked, as before: CONN-06 (needs a Mac), PHONE-01 and PHONE-05 (need a real phone).

## Scripts that were changed

The app changed on purpose, so the scripts had to:

- Titles start with a capital letter now (#677).
- A sent message goes to the top (CHAT-07), so the diff is opened at the composer.
- A thread goes on by itself after a restart (#695), so BACK-06 looks only at the thread that was stopped.
- Nova leaves "Always allow" to Claude Code (#714). The stand-in for Claude Code now keeps that rule as the real one does; before, it asked again and PERM-04 failed wrongly.
- CHAT-02 finds a message by its text, and CHAT-35 really searches.
- CHAT-09, 10, 12, 13, 17 and 27 have a group of their own, `turn` with `turnagain`, for both apps. It looks at a turn about seven times a second until it ends.
- New groups: `more`, and `phonemore` and `phoneconn` for the phone.
- The phone build has the calls `keepUnsent` and `retryForUnsent` (#716).

## How it was checked

- **Desktop**: the real window on a Linux VM, with real key presses and mouse clicks, its own data folder and its own hub. Some things can differ on a Mac, above all keyboard focus.
- **Second run**: only with the stand-in, not with the real Claude Code.
- **Agent**: a scripted stand-in for the Claude Code CLI, so that rare states (overload, usage limit, compaction) can be shown at will. CHAT-10, CHAT-19, CHAT-21, COMP-14, PERM-12, PERM-14, PERM-16 and PERM-17 were also tried with the real Claude Code. Codex and Antigravity weren't tried. The groups LIST to SET and PHONE were tried only with the stand-in.
- **Phone**: the phone's real interface in a 390 × 844 window, connected to the same hub. That isn't a phone: touch gestures, the on-screen keyboard and suspending the app can't be tried this way.
- **GitHub**: a stand-in for `gh` with one made-up pull request. Notifications went to a stand-in for the system's notification service.
- Results come from the running app. The code was only read to find the setting of COMP-16, how the phone queues (COMP-10) and saves drafts (COMP-04), and to confirm that nothing handles retries (CHAT-27).
- To repeat it, see `scripts/standard-check/README.md`.

## Results

An empty "Phone now" means that it wasn't tried again on the phone.

| ID | Before | Now | What happened before | What happens now | Phone before | Phone now |
| --- | --- | --- | --- | --- | --- | --- |
| CHAT-01 | works | works | Opens at the end. | Tried again. | works |  |
| CHAT-02 | different | different | Comes back at the end of the chat, not at the message you were reading. | Works in a finished chat and when much of the chat stands below. While a reply is being written, it still opens at the end if less than about a quarter of the view was below you and the reply then grew. | same as desktop | works in a finished chat; not tried while a reply is being written |
| CHAT-03 | works | works | Follows the text. | Tried again. | works |  |
| CHAT-04 | works | works | The paragraph being read doesn't move by a pixel, also as the reply ends. | Tried again. | works |  |
| CHAT-05 | works | works | "Jump to latest". | Tried again. | works | works |
| CHAT-06 | works | works | Within 0.3 s, also with a hub that doesn't answer. | Not tried again. | not checked |  |
| CHAT-07 | different | works | Your message appears at the bottom, and each new line of the reply pushes it up until it is out of view. | Your message goes to the top and stays there. | same as desktop | works |
| CHAT-08 | works | works | "Thinking…" at once. | Tried again. | works |  |
| CHAT-09 | different | works | "Thinking…" stays under the text the whole time that it streams. | The line is gone from the first word of the text on, also for text after a pause. In a pause without text it stands below the text, as the agent is still at work. | same as desktop | works |
| CHAT-10 | different | works | All tool calls of a turn stand in one line at the top, all thoughts in one block below it, and then all texts joined together. So "I look at the files", the command and "Now I read the cart" lose their order. Confirmed with the real agent. | Thoughts, text and tools stand in the order in which they happened: at every look during the turn, at its end, after you open another chat and come back, and after a restart of app and hub. Six tools in a row stand in order too. | same as desktop | works |
| CHAT-11 | different | different | Only the word "Thinking" stands there, with no first lines. A click opens all thoughts of the turn at once. | Being built, left out. | same as desktop |  |
| CHAT-12 | missing | missing | There is no time beside "Thinking…". | No time beside "Thinking…". Being built. | same as desktop | missing |
| CHAT-13 | different | different | Tools fold into one line, but its time is that of the tools, not of the whole turn. The texts between the tools stay open. | The status goes away and the final answer stands open, but thoughts, texts and tools before it stay as seven rows, each group of tools with its own time. Being built. | same as desktop | different, the same |
| CHAT-14 | different | different | Built-in tools show their command or path, but "Read" shows a long absolute path that is cut before the file's name. MCP tools show their internal name and raw input. | Commands and files are named shortly, and an MCP tool by its name in words. But a search within a folder shows the folder and not what was searched for: `Searched for "/home/…"`. Not tried any further. | same as desktop | different, the same |
| CHAT-15 | different | different | Fine for built-in tools. An MCP result is shown as raw JSON. | Being built, left out. | not checked |  |
| CHAT-16 | works | works | One group per turn. Its summary is only a count. | Not tried again. | works |  |
| CHAT-17 | works | works | Marked as failed. The error text stands there twice. | Marked as failed on the group and on its row, and a click shows the exit code and the error. That text still stands there twice, once grey and once red. | works | works, the text twice too |
| CHAT-18 | works | works | A card opens the diff beside the chat. | Tried again. | works |  |
| CHAT-19 | works | works | Better. The agent's own list, with its count: "To-dos 1/5" at the composer. | Tried again. | works, the bar is at the top |  |
| CHAT-20 | works | works | Better. Nothing at the composer. The panel says "The agent has no to-dos now". | Tried again. | works |  |
| CHAT-21 | works | works | Better. Nothing says "active" after a stop. | Not tried again. | works |  |
| CHAT-22 | works | works | Better. "Compacting…". | Not tried again. | not checked |  |
| CHAT-23 | works | works | Better. "Context compacted · 180K → 21K tokens". | Tried again. | works |  |
| CHAT-24 | different | different | Text and results stay, but a command that you stopped is marked "failed" in red. | Being built, left out. | same as desktop |  |
| CHAT-25 | works | works | One "Stopped", also after a restart. A second stop wasn't tried. | Tried again. | works |  |
| CHAT-26 | works | works | Red, with the reason. It stands there twice: in the chat and above the composer. | Tried again. | works | works |
| CHAT-27 | missing | missing | "Thinking…" for as long as the provider is overloaded, with no word about it. | Only "Thinking…" for the whole overload. Being built. | same as desktop | missing |
| CHAT-28 | works | works | Names the limit and the time. | Not tried again. | works |  |
| CHAT-29 | different | different | Nova always continues by itself, about 90 s after the reset. It says so, but this chat's resume can't be cancelled there; there is one switch for all chats in Settings > General. | Being built, left out. | not checked |  |
| CHAT-30 | works | works | Tried with 70 turns. | Not tried again. | not checked |  |
| CHAT-31 | works | works | No changed pixels in finished text. | Tried again. | not checked |  |
| CHAT-32 | works | works |  | Tried again. | the button is there, copying wasn't tried |  |
| CHAT-33 | different | different | Copies the whole reply without tools, but the button also shows while the reply is still being written. | Being built, left out. | not checked |  |
| CHAT-34 | works | works | For links and paths in code style. A bare path such as src/cart.js:2 isn't a link. | Tried again. | not checked |  |
| CHAT-35 | missing | works | Ctrl+F does nothing. | Ctrl+F searches the whole chat, also in folded tool calls. Says when there is no match. Escape closes it. | not checked | works |
| COMP-01 | missing | works | The cursor isn't in the field after opening a chat, after Ctrl+N or after sending from the start page. |  | not checked |  |
| COMP-02 | different | different | Not after you answer a question. | As a turn ends and after answering with keys. Not after answering a question or an approval with the mouse: what you type goes nowhere. | not checked |  |
| COMP-03 | works | works | Better. Each chat keeps its own draft. | Tried again. | works | works |
| COMP-04 | works | works | Better. The draft is there after quitting and starting again. | Tried again. | not checked again; the code saves it when the system suspends the app, which can't be tried here |  |
| COMP-05 | different | works | Enter and Shift+Enter work. There is no setting to swap them. | The setting "Enter in the message field": "Sends" or "New line". | not checked |  |
| COMP-06 | works | works |  | Tried again. | not checked |  |
| COMP-07 | works | works |  | Tried again. | works | works |
| COMP-08 | works | works | Within 0.3 s. | Not tried again. | works |  |
| COMP-09 | works | works | Only while the cursor is in the field, see COMP-01. | Tried again. | not applicable |  |
| COMP-10 | works | works | "Queued follow-ups" at the composer. | Tried again. | works with a queue made on the desktop; queueing needs a long press, which a mouse can't do here |  |
| COMP-11 | different | different | "Send now" and "Cancel" are there, editing isn't. | Still only "Send now" and "Cancel". | same as desktop | same as desktop |
| COMP-12 | missing | missing | A queued message can't be edited. | Still no editing. | not checked |  |
| COMP-13 | works | works |  | Tried again. | not checked |  |
| COMP-14 | different | different | The queue stays, but it says "Runs next when current turn settles" although nothing runs. "Send now" on the first starts it again. With the real agent, a steered message that was still waiting then stands in the chat as if sent and in the queue too. | Still "Runs next when current turn settles" although nothing runs, also 40 minutes later. | not checked | different: "Queued for after this turn (2)" although nothing runs |
| COMP-15 | works | works |  | Tried again. | works |  |
| COMP-16 | different | works | The setting works (Settings > Models & providers). No key does the other one, only a button. Ctrl+Enter sends and then jumps to the next chat that needs you. | Ctrl+Shift+Enter does the other one. | not checked |  |
| COMP-17 | works | works | Pasting an image. Dropping a file wasn't tried. | Not tried again. | works |  |
| COMP-18 | different | works | The message doesn't go without the file, but it also doesn't go by itself when the upload is done: a notice says so, and you have to send again. | Goes by itself once the upload is done. | not checked |  |
| COMP-19 | missing | works | 3,000 pasted lines go into the field, and then stand in the chat in full. The agent gets all of it. | A chip in the field. The agent gets the text as an attached file. | not checked |  |
| COMP-20 | works | works | Better. Arrows, Enter and Tab pick from the list. | Tried again. | a tap picks |  |
| COMP-21 | works | works | Better. Enter picks from the list. | Tried again. | a tap picks; plain text too |  |
| COMP-22 | works | works | Better. Up brings back the last message. | Tried again. | not applicable |  |
| COMP-23 | works | works |  | Tried again. | not checked |  |
| COMP-24 | missing | works | No search. What you type goes into the message field, and Enter sends it. | Search, and Enter chooses. | no search | works |
| COMP-25 | different | works | The effort is beside the model, but also for a model that the agent reports without effort levels. |  | not checked |  |
| COMP-26 | works | works | "Not sent, or no answer came", with "Send again" and "Discard". | Not tried again. | not checked |  |
| COMP-27 | different | different | Edited in its place in the chat. The older version stays reachable. The cursor isn't in the field, and it doesn't ask about files. | Being built, left out. | not checked |  |
| COMP-28 | works | works | One group "Queued follow-ups (2)", one short row each, "Send now" and "Cancel" always visible. But a message sent into the running turn waits in another place: in the chat, with a small clock. | Not tried again. | works, with the same two places |  |
| PERM-01 | works | works |  | Tried again. | works |  |
| PERM-02 | works | works |  | Tried again. | works |  |
| PERM-03 | works | works |  | Tried again. | not checked |  |
| PERM-04 | works | works | "Always allow". | Tried again. | the button is there, not tried |  |
| PERM-05 | different | different | There is no place for a reason. The agent only hears "Denied by user". | A text typed at the card isn't passed on. The agent still hears only "Denied by user". | same as desktop | same as desktop |
| PERM-06 | different | different | Enter does nothing. Escape stops the whole turn instead of denying. Ctrl+Enter allows. | As before. | not applicable |  |
| PERM-07 | works | works |  | Tried again. | works |  |
| PERM-08 | different | works | Number and letter keys choose and Enter goes on; the cards show letters only. The arrow keys do nothing. | Numbers and arrows. | not applicable |  |
| PERM-09 | works | works | With arrows. The title of the first question stays above all of them. | Tried again. | works, same title |  |
| PERM-10 | works | works | As long as you stay in the chat, see COMP-03. | Tried again. | works |  |
| PERM-11 | different | works | The question is there, but starts again at the first one with nothing chosen. | The step and what you chose are kept. | works | works |
| PERM-12 | missing | works | Only "1 tool action" shows. Question and answer are inside it as raw JSON. Confirmed with the real agent. | "Your answers", with question and answer. | same as desktop | works |
| PERM-13 | works | works |  | Tried again. | works; the current mode's name is cut ("Ask for a") |  |
| PERM-14 | works | works | With the real agent. | Not tried again. | not checked |  |
| PERM-15 | different | works | "Plan mode" stands beside the chat's title, not at the composer. On the start page nothing shows it. Only /plan turns it on, not the access picker. | "Plan" shows at the composer and on the start page, and the access picker has it. | works | works |
| PERM-16 | missing | works | The card says "Claude wants to exit plan mode and start implementing" and doesn't show the plan. "View diff" on the plan's file says "This file isn't among this thread's changes", so you can't read what you approve. Confirmed with the real agent. | The plan is on the card, and what you ask to change reaches the agent. The card stands above the text written before it (CHAT-10). | same as desktop | different: the plan can be read and answered, but if the chat is open as the plan comes, it stands there twice until the chat is opened again |
| PERM-17 | different | works | The work starts, but the chat stays marked as "Plan mode". |  | same as desktop | works |
| PERM-18 | works | works | Approvals and questions. | Tried again. | not checked |  |
| LIST-01 | works | works | New since #672. | Not tried again. | works |  |
| LIST-02 | works | works | The row says so in place, but also moves to the group "Working". | Not tried again. | not checked |  |
| LIST-03 | works | works | "Approve plan", "Allow Bash", the question's header, or "Failed". | Tried again. | "Approve plan" seen, the others not checked |  |
| LIST-04 | missing | works | The start of your message stays the title. Works with #677. |  | same as desktop |  |
| LIST-05 | works | works | With "Rename…" in the row's menu. A double click does nothing. | Tried again. | not checked |  |
| LIST-06 | missing | works | Opens a new thread. Works with #677. |  | not checked |  |
| LIST-07 | different | works | Rows move under the mouse: a click on one thread opened another one, in all three runs of the script. |  | not checked |  |
| LIST-08 | different | works | "New thread: <your text>" is chosen first, so Enter goes to the start page. The matching thread stands out of sight at the bottom of "40 results". | The matching thread is chosen first. | different: the search only looks in the open tab. It says "No matching threads" for a thread that is working, beside "Working 1" | works |
| LIST-09 | different | works | "No threads yet" and "Get started 0 of 3" while the list of the hub hasn't come. | "Loading threads…". | not checked |  |
| NEW-01 | different | works | The page and project are right, but the cursor isn't in the field. What you type goes nowhere, and a space can press a row of the sidebar. |  | same: the field isn't focused | different: the field still isn't focused |
| NEW-02 | works | works | New since #669. | Tried again. | works |  |
| NEW-03 | works | works | But it says "on this Mac" for a hub on Linux. | Says "on this computer" now. | works |  |
| NEW-04 | works | works | All worktrees stand in one long list without a search. | Tried again. | the button is there, choosing wasn't tried |  |
| NEW-05 | works | works | The worktree and its files stay. The delete dialog doesn't say so. | Tried again. | not checked |  |
| DIFF-01 | different | works | Right after the first turn. After the next turn without changes, even a plain question, the count is gone at the composer, in the row and in the overview, although the files are still uncommitted. The turn's card has no numbers. | The count stays after a turn without changes: at the composer, in the row and in the overview. The turn's own card still has no numbers. | same as desktop | works |
| DIFF-02 | works | works |  | Tried again. | the comment field and "Add to chat" are there; sending wasn't tried |  |
| DIFF-03 | different | different | Pushing is separate, but you can't choose files: everything is committed. Commit, push and pull request are icons without text. | Files still can't be chosen. "Commit" and "Commit & Push" are two buttons with text now. | not checked |  |
| DIFF-04 | works | works | In the thread's overview, refreshed each minute. An open page of the pull request still said "open" 75 to 90 s after the merge, and the row in the sidebar shows no pull request. | As before; an open page of the pull request still said "open" 75 s after the merge. | not checked |  |
| DIFF-05 | different | different | The failed check is named only on the pull request's page, not in the thread. No single action hands it to the agent. | As before. | not checked |  |
| BACK-01 | different | different | Each subagent has a row, but no transcript to open. Its texts and tools stand among the agent's own. "Cancel" on a row stops the whole run. | Being built, left out. | same as desktop |  |
| BACK-02 | different | different | Only "Waiting for background work" with Stop: no name, no list. | Being built, left out. | not checked |  |
| BACK-03 | works | works |  | Not tried again. | not checked |  |
| BACK-04 | works | works | The text is the start of the reply, not its end. | Tried again. | see PHONE-05 |  |
| BACK-05 | works | works |  | Tried again. | see PHONE-05 |  |
| BACK-06 | works | works |  | Tried again. | see PHONE-05 |  |
| BACK-07 | works | works |  | Tried again. | see PHONE-05 |  |
| CONN-01 | works | works | Within 1 s when the line is cut; messages and draft stay. A hub that hangs still shows a green dot after 30 s. | Tried again. | different: the Inbox says "Reconnecting to hub…", but an open chat says nothing, not even after 15 s | works: an open chat says "Reconnecting to hub" too |
| CONN-02 | different | works | "Not sent, or no answer came", with "Send again" and "Discard". It doesn't go out by itself after the return. | Waits, and goes out once by itself after the return. | same as desktop | works |
| CONN-03 | different | works | The reply stays, but says only "Stopped", as if you had stopped it, and doesn't go on. A thread that waited for your answer loses "Needs you" without a word. | "Cut off by a restart", and it goes on by itself, once. | not checked |  |
| CONN-04 | different | different | In order, and nothing goes out. But it says "Runs next when current turn settles" instead of that it is paused. | Changed: the cut-off turn goes on by itself, and then the queue goes out in order by itself. It isn't paused. | not checked |  |
| CONN-05 | works | works | Asks: quit and stop, keep running in the background, or cancel. | Tried again. | not applicable |  |
| CONN-06 | not checked | not checked | "Keep awake while running" is there. Whether a Mac stays awake can't be tried on Linux; the code does nothing on other systems. |  | not applicable |  |
| SET-01 | different | different | The meter is there, but the hover says only "Context window usage", no numbers. | The hover has the numbers now, "Context 120K / 200K (60%)". But before the first report it shows an estimate as if it were real, "Context 1.3K / 200K (1%)". | works: a tap shows "900 / 200K" and more |  |
| SET-02 | works | works | The ring at the foot of the sidebar. Its tooltip says "46% left", the window behind it "54%" used. | Tried again. | different: only under More > Settings | different: still only under More > Settings |
| SET-03 | works | works |  | Tried again. | not checked |  |
| SET-04 | works | works |  | Tried again. | not checked |  |

The PHONE rows only exist there:

| ID | Before | Now | What happened before | What happens now |
| --- | --- | --- | --- | --- |
| PHONE-01 | not checked | not checked | Needs the real on-screen keyboard. | Still can't be checked here. |
| PHONE-02 | different | different | Works on a phone. At 1024 points wide, the chat still fills the whole width and the list isn't beside it. | As before. |
| PHONE-03 | works | works | For what was tried: settling, snoozing, copying and line comments have visible buttons. Not every hover action was compared. | Not tried again. |
| PHONE-04 | works | works | For threads opened since the app started. One that wasn't opened yet shows "Loading messages…" for as long as the connection is away. Not tried after a restart of the app without a connection. | Not tried again. |
| PHONE-05 | not checked | not checked | Needs a real phone and push notifications. | Still can't be checked here. |

## Seen on the way in the run before

- When the agent sets its to-do list, Nova asks for permission first, under the name `mcp__nova__todos_set`.
- The start page says "on this Mac" for a hub on Linux.
- The description of Settings > General names "submit behavior", and that of Settings > Threads "automatic title generation". Neither has a setting there.
- While nothing happens, the times in the sidebar stand still: a row says "now" while its chat says 2 minutes.
- On the phone, the page of a diff marks "More" in the tab bar.

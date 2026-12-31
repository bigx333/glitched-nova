package toolview

// arg says how the object of a sentence reads.
type arg uint8

const (
	plain   arg = iota
	file        // a path: its name, with the folder in the opened call
	quoted      // what was looked for
	command     // a shell command, without what only sets it up
	thread      // the ID of a thread: its title
	address     // a URL: its host and path
)

// tool is how a call reads. doing and done are the sentence while it runs and
// after, with % for the object, and without its first word % the object stands
// alone. none is the sentence after it without an object.
type tool struct {
	icon              string
	doing, done, none string
	arg               arg
	keys              []string // where the object is, the first that is there
}

func t(icon, doing, done, none string, a arg, keys ...string) tool {
	return tool{icon, doing, done, none, a, keys}
}

var (
	shell    = t("terminal", "Running %", "Ran %", "Ran a command", command, "command", "cmd")
	readFile = t("doc.text", "Reading %", "Read %", "Read a file", file, "file_path", "path", "notebook_path")
	editFile = t("square.and.pencil", "Editing %", "Edited %", "Edited files", file, "file_path", "path", "notebook_path")
	find     = t("magnifyingglass", "Searching for %", "Searched for %", "Searched the files", quoted, "pattern", "query")
	web      = t("globe", "Searching the web for %", "Searched the web for %", "Searched the web", quoted, "query")
	fetch    = t("globe", "Reading %", "Read %", "Read a web page", address, "url")
	helper   = t("sparkles", "Asking a helper: %", "Asked a helper: %", "Asked a helper", plain, "description", "prompt")
	message  = t("text.bubble", "Sending a message to %", "Sent a message to %", "Sent a message", thread, "to", "thread_id", "threadId")
)

// agentTools are the tools that the agents bring along, by their name in lower
// case.
var agentTools = map[string]tool{
	"bash": shell, "shell": shell, "exec": shell, "command": shell, "commandexecution": shell, "run_command": shell, "shell_command": shell, "exec_command": shell, "execute": shell,
	"bashoutput": t("terminal", "Checking a command", "Checked on a command", "Checked on a command", plain),
	"killshell":  t("stop", "Stopping a command", "Stopped a command", "Stopped a command", plain),
	"read":       readFile, "view": readFile, "read_file": readFile, "file_read": readFile,
	"edit": editFile, "multiedit": editFile, "notebookedit": editFile, "file_edit": editFile, "str_replace_editor": editFile, "apply_patch": editFile, "filechange": editFile,
	"write": t("square.and.pencil", "Writing %", "Wrote %", "Wrote a file", file, "file_path", "path"),
	"grep":  find, "search": find,
	"glob":  t("magnifyingglass", "Looking for files %", "Looked for files %", "Looked for files", quoted, "pattern"),
	"find":  t("magnifyingglass", "Looking for files %", "Looked for files %", "Looked for files", quoted, "pattern"),
	"ls":    t("folder", "Listing %", "Listed %", "Listed a folder", file, "path"),
	"agent": helper, "task": helper, "subagent": helper,
	"websearch": web, "web_search": web, "webfetch": fetch, "web_fetch": fetch,
	"todowrite":  t("checkmark.circle", "Updating the to-do list", "Updated the to-do list", "Updated the to-do list", plain),
	"toolsearch": t("wrench.and.screwdriver", "Looking for tools: %", "Looked for tools: %", "Looked for tools", plain, "query"),
	"skill":      t("sparkles", "Using the skill %", "Used the skill %", "Used a skill", plain, "skill"),
}

// novaTools are Nova's own. The rest read as those of any server do.
var novaTools = map[string]tool{
	"message_agent":     message,
	"crew_message":      message,
	"subagent_message":  message,
	"crew_spawn":        t("sparkles", "Starting crew: %", "Started crew: %", "Started crew", plain, "title"),
	"subagent_create":   t("sparkles", "Starting a helper: %", "Started a helper: %", "Started a helper", plain, "title"),
	"crew_read":         t("text.bubble", "Reading %", "Read %", "Read a crew thread", thread, "thread_id"),
	"crew_stop":         t("stop", "Stopping %", "Stopped %", "Stopped crew", thread, "thread_id"),
	"crew_remove":       t("trash", "Removing %", "Removed %", "Removed crew", thread, "thread_id"),
	"crew_wait":         t("clock", "Waiting for %", "Waited for %", "Waited for crew", thread, "thread_id", "thread_ids"),
	"crew_list":         t("sparkles", "Listing the crew", "Listed the crew", "Listed the crew", plain),
	"wait":              t("clock", "Waiting for %", "Waited for %", "Waited", thread, "thread_ids"),
	"thread_get":        t("text.bubble", "Reading %", "Read %", "Read this thread", thread, "thread_id"),
	"thread_archive":    t("archivebox", "Archiving %", "Archived %", "Archived a thread", thread, "thread_id"),
	"thread_rename":     t("pencil", "Renaming the thread to %", "Renamed the thread to %", "Renamed the thread", quoted, "title"),
	"thread_list":       t("text.bubble", "Listing threads", "Listed threads", "Listed threads", plain),
	"thread_read_item":  t("text.bubble", "Reading a message", "Read a message", "Read a message", plain),
	"issue_create":      t("exclamationmark.circle", "Creating issue: %", "Created issue: %", "Created an issue", plain, "title"),
	"issue_update":      t("exclamationmark.circle", "Updating issue %", "Updated issue %", "Updated an issue", plain, "title", "issue_id", "id"),
	"issue_comment":     t("text.bubble", "Commenting on issue %", "Commented on issue %", "Commented on an issue", plain, "issue_id", "id"),
	"issue_list":        t("exclamationmark.circle", "Listing issues", "Listed issues", "Listed issues", plain),
	"pr_comment":        t("arrow.triangle.branch", "Commenting on pull request %", "Commented on pull request %", "Commented on a pull request", plain, "number", "pr"),
	"pr_checks":         t("arrow.triangle.branch", "Checking pull request %", "Checked pull request %", "Checked a pull request", plain, "number", "pr"),
	"drive_read":        t("externaldrive", "Reading % on the Drive", "Read % on the Drive", "Read a file on the Drive", file, "path"),
	"drive_write":       t("externaldrive", "Writing % to the Drive", "Wrote % to the Drive", "Wrote a file to the Drive", file, "path"),
	"memory_save":       t("bookmark", "Remembering %", "Remembered %", "Saved a memory", quoted, "title", "name", "content"),
	"todos_set":         t("checkmark.circle", "Updating the to-do list", "Updated the to-do list", "Updated the to-do list", plain),
	"todos_get":         t("checkmark.circle", "Reading the to-do list", "Read the to-do list", "Read the to-do list", plain),
	"tool_search":       t("wrench.and.screwdriver", "Looking for tools: %", "Looked for tools: %", "Looked for tools", plain, "query"),
	"clarify_questions": t("questionmark.circle", "Asking you: %", "Asked you: %", "Asked you something", plain, "title"),
	"show_image":        t("photo", "Showing %", "Showed %", "Showed a picture", file, "path"),
	"sandbox_create":    t("desktopcomputer", "Creating a machine", "Created a machine", "Created a machine", plain),
	"automation_create": t("clock", "Creating automation: %", "Created automation: %", "Created an automation", plain, "name", "title"),
}

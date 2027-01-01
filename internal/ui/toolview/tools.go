package toolview

// arg says how the object of a sentence reads.
type arg uint8

const (
	plain   arg = iota
	file        // a path: from the project's folder on
	quoted      // what was looked for
	command     // a shell command, without what only sets it up
	thread      // the ID of a thread: its title
	address     // a URL: its host and path
	tools       // a search for tools: their names, or its words
)

// tool is how a call reads: a sentence with % for the object, and one for a call
// without an object. It stays the same while the call runs, which its sign says.
type tool struct {
	icon       string
	with, none string
	arg        arg
	keys       []string // where the object is, the first that is there
	folder     []string // where the folder is that it looks in
}

func t(icon, with, none string, a arg, keys ...string) tool {
	return tool{icon, with, none, a, keys, nil}
}

// search is t for a tool that looks for something in the files.
func search(with, none string) tool {
	s := t("magnifyingglass", with, none, quoted, "pattern", "globPattern", "Pattern", "query", "Query")
	s.folder = []string{"path", "directory", "target_directory", "targetDirectory", "SearchPath", "SearchDirectory"}
	return s
}

var (
	shell     = t("terminal", "Ran %", "Ran a command", command, "command", "cmd")
	readFile  = t("doc.text", "Read %", "Read a file", file, "file_path", "path", "notebook_path")
	editFile  = t("square.and.pencil", "Edited %", "Edited files", file, "file_path", "path", "notebook_path")
	writeFile = t("square.and.pencil", "Wrote %", "Wrote a file", file, "file_path", "path")
	find      = search("Searched for %", "Searched the files")
	findFiles = search("Looked for files %", "Looked for files")
	web       = t("globe", "Searched the web for %", "Searched the web", quoted, "query")
	fetch     = t("globe", "Read %", "Read a web page", address, "url")
	helper    = t("sparkles", "Asked a helper: %", "Asked a helper", plain, "description", "prompt")
	todos     = t("checkmark.circle", "Updated to-dos", "Updated to-dos", plain)
	message   = t("text.bubble", "Sent a message to %", "Sent a message", thread, "to", "thread_id", "threadId")
)

// agentTools are the tools that the agents bring along, by their name in lower
// case.
var agentTools = map[string]tool{
	"bash": shell, "shell": shell, "exec": shell, "command": shell, "commandexecution": shell, "run_command": shell, "shell_command": shell, "exec_command": shell, "execute": shell,
	"bashoutput": t("terminal", "Checked on a command", "Checked on a command", plain),
	"killshell":  t("stop", "Stopped a command", "Stopped a command", plain),
	"read":       readFile, "view": readFile, "read_file": readFile, "file_read": readFile,
	"edit": editFile, "multiedit": editFile, "notebookedit": editFile, "file_edit": editFile, "str_replace_editor": editFile, "edit_file": editFile, "apply_patch": editFile, "filechange": editFile,
	"write":      writeFile,
	"write_file": writeFile,
	"grep":       find, "search": find,
	"glob": findFiles, "find": findFiles,
	"ls":    t("folder", "Listed %", "Listed a folder", file, "path"),
	"agent": helper, "task": helper, "subagent": helper,
	"websearch": web, "web_search": web, "webfetch": fetch, "web_fetch": fetch,
	"todowrite": todos, "update_plan": todos, "todo_write": todos, "todolist": todos, "todo_list": todos, "plan": todos,
	"taskcreate": t("checkmark.circle", "Added a to-do: %", "Added a to-do", plain, "subject"),
	"taskupdate": t("checkmark.circle", "Updated a to-do: %", "Updated a to-do", plain, "subject"),
	"toolsearch": t("wrench.and.screwdriver", "Looked for tools: %", "Looked for tools", tools, "query"),
	"skill":      t("sparkles", "Used the skill %", "Used a skill", plain, "skill"),
}

// novaTools are Nova's own. The rest read as those of any server do.
var novaTools = map[string]tool{
	"message_agent":     message,
	"crew_message":      message,
	"subagent_message":  message,
	"crew_spawn":        t("sparkles", "Started crew: %", "Started crew", plain, "title"),
	"subagent_create":   t("sparkles", "Started a helper: %", "Started a helper", plain, "title"),
	"crew_read":         t("text.bubble", "Read %", "Read a crew thread", thread, "thread_id"),
	"crew_stop":         t("stop", "Stopped %", "Stopped crew", thread, "thread_id"),
	"crew_remove":       t("trash", "Removed %", "Removed crew", thread, "thread_id"),
	"crew_wait":         t("clock", "Waited for %", "Waited for crew", thread, "thread_id", "thread_ids"),
	"crew_list":         t("sparkles", "Listed the crew", "Listed the crew", plain),
	"wait":              t("clock", "Waited for %", "Waited", thread, "thread_ids"),
	"thread_get":        t("text.bubble", "Read %", "Read this thread", thread, "thread_id"),
	"thread_archive":    t("folder", "Archived %", "Archived a thread", thread, "thread_id"),
	"thread_rename":     t("square.and.pencil", "Renamed the thread to %", "Renamed the thread", quoted, "title"),
	"thread_list":       t("text.bubble", "Listed threads", "Listed threads", plain),
	"thread_read_item":  t("text.bubble", "Read a message", "Read a message", plain),
	"issue_create":      t("tag", "Created issue: %", "Created an issue", plain, "title"),
	"issue_update":      t("tag", "Updated issue %", "Updated an issue", plain, "title", "issue_id", "id"),
	"issue_comment":     t("text.bubble", "Commented on issue %", "Commented on an issue", plain, "issueId", "issue_id", "id"),
	"issue_list":        t("tag", "Listed issues", "Listed issues", plain),
	"pr_comment":        t("arrow.triangle.branch", "Commented on pull request %", "Commented on a pull request", plain, "number", "pr"),
	"pr_checks":         t("arrow.triangle.branch", "Checked pull request %", "Checked a pull request", plain, "number", "pr"),
	"drive_read":        t("externaldrive", "Read % on the Drive", "Read a file on the Drive", file, "path"),
	"drive_write":       t("externaldrive", "Wrote % to the Drive", "Wrote a file to the Drive", file, "path"),
	"memory_save":       t("brain", "Remembered %", "Saved a memory", quoted, "title", "name", "content"),
	"todos_set":         todos,
	"todos_get":         t("checkmark.circle", "Read the to-dos", "Read the to-dos", plain),
	"tool_search":       t("wrench.and.screwdriver", "Looked for tools: %", "Looked for tools", tools, "query"),
	"clarify_questions": t("questionmark.circle", "Asked you: %", "Asked you something", plain, "title"),
	"show_image":        t("photo", "Showed %", "Showed a picture", file, "path"),
	"sandbox_create":    t("externaldrive", "Created a machine", "Created a machine", plain),
	"automation_create": t("clock", "Created automation: %", "Created an automation", plain, "name", "title"),
}

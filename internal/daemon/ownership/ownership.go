// Package ownership says who owns each kind of data that a daemon stores.
//
// A managed sandbox runs a complete daemon, but its machine can disappear at
// any moment. Everything the user would miss has to end up on the hub, so each
// database table and each name in the data directory is listed here with its
// class. Tests fail when the daemon stores something that isn't listed.
//
// A paired machine that the user owns keeps its own data and is not covered.
package ownership

// Class says where data belongs and what happens to it when a sandbox is gone.
type Class string

const (
	// HubOwned data has its only authoritative copy on the hub. Tools on a
	// sandbox ask the hub to read or change it.
	HubOwned Class = "hub-owned"
	// Produced data is made on the sandbox by its threads. The sandbox keeps it
	// until the hub has confirmed that it stored it for good.
	Produced Class = "produced"
	// Code is commits and uncommitted changes. It has to be saved off the
	// sandbox so that another one can continue.
	Code Class = "code"
	// Disposable data is rebuilt or no longer needed when the sandbox is gone.
	Disposable Class = "disposable"
	// Machine data describes one daemon and means nothing on another: its
	// identity, its pairing, and the records a hub keeps about its hosts.
	Machine Class = "machine"
)

// Durable reports whether losing data of this class loses something the user
// would miss.
func (c Class) Durable() bool { return c == HubOwned || c == Produced || c == Code }

// Valid reports whether c is one of the classes above.
func (c Class) Valid() bool { return c.Durable() || c == Disposable || c == Machine }

// Entry is one table or one name in the data directory.
type Entry struct {
	Name  string
	Class Class
	// Data names what the user would miss, for the durable classes. The kill
	// test (TestSandboxVanishes in internal/daemon/server) makes one of each on
	// a sandbox, destroys the sandbox, and asks the hub for it.
	Data []string
	// Why explains a class that isn't obvious from the name.
	Why string
}

func e(class Class, name string, data ...string) Entry {
	return Entry{Name: name, Class: class, Data: data}
}

func note(class Class, name, why string) Entry {
	return Entry{Name: name, Class: class, Why: why}
}

// Tables lists every table of nova.sqlite.
var Tables = []Entry{
	e(HubOwned, "projects", "projects"),
	e(HubOwned, "project_repos", "projects"),
	e(HubOwned, "project_copies", "projects"),
	e(HubOwned, "project_setups", "project setup"),
	e(HubOwned, "env_vars", "environment variables"),
	e(HubOwned, "folders", "folders"),
	e(HubOwned, "folder_items", "folders"),
	e(HubOwned, "tags", "tags"),
	e(HubOwned, "thread_tags", "tags"),
	e(HubOwned, "issues", "issues"),
	e(HubOwned, "issue_states", "issue states"),
	e(HubOwned, "issue_labels", "issue labels"),
	e(HubOwned, "issue_label_assignments", "issue labels"),
	e(HubOwned, "issue_comments", "issue comments"),
	e(HubOwned, "issue_relations", "issue relations"),
	e(HubOwned, "issue_links", "issue links"),
	e(HubOwned, "issue_takeovers", "issues"),
	e(HubOwned, "github_issue_sync", "issues"),
	e(HubOwned, "github_issue_links", "issues"),
	e(HubOwned, "github_comment_links", "issue comments"),
	e(HubOwned, "automations", "automations"),
	e(HubOwned, "automation_runs", "automation runs"),
	e(HubOwned, "drive_volumes", "drive"),
	e(HubOwned, "drive_entries", "drive"),
	e(HubOwned, "drive_versions", "drive"),
	e(HubOwned, "memory_topics", "memories"),
	e(HubOwned, "skills", "skills"),
	e(HubOwned, "mcp_servers", "MCP servers"),
	e(HubOwned, "settings", "settings"),
	e(HubOwned, "pr_autopilot", "linked pull requests"),
	e(HubOwned, "pool_accounts", "provider accounts"),
	e(HubOwned, "pool_active_account", "provider accounts"),
	e(HubOwned, "pool_thread_bypass", "provider accounts"),
	e(HubOwned, "crew_links", "crew"),
	e(HubOwned, "remote_captains", "crew"),
	e(HubOwned, "waiting_messages", "waiting messages"),
	e(HubOwned, "thread_reads", "threads"),

	e(Produced, "threads", "threads", "todos"),
	e(Produced, "subagent_states", "subagents"),
	e(Produced, "subagent_publications", "subagents"),
	e(Produced, "runs", "runs"),
	e(Produced, "messages", "messages"),
	e(Produced, "turn_items", "turn items"),
	e(Produced, "runtime_requests", "requests"),
	e(Produced, "queued_messages", "queued messages"),
	e(Produced, "reply_actions", "reply actions"),
	e(Produced, "checkpoints", "diffs"),
	e(Produced, "turn_diffs", "diffs"),
	e(Produced, "usage_ledger", "usage"),
	e(Produced, "notifications", "notifications"),
	e(Produced, "attachments", "attachments"),
	e(Produced, "visual_artifacts", "visuals"),
	e(Produced, "thread_artifacts", "artifacts"),
	e(Produced, "dismissed_artifacts", "artifacts"),
	e(Produced, "crew_outbox", "crew"),
	e(Produced, "issue_outbox", "waiting issue changes"),
	// The hub's copies of what comes from its sandboxes.
	e(Produced, "crew_inbox", "crew"),
	e(Produced, "remote_threads_replica", "threads", "requests", "queued messages", "reply actions"),
	e(Produced, "remote_messages_replica", "messages"),
	e(Produced, "remote_turn_items_replica", "turn items"),
	e(Produced, "remote_visuals_replica", "visuals"),

	note(Disposable, "worktrees", "where checkouts are on this disk; the code in them is listed under Files"),
	note(Disposable, "events", "replay log for clients that reconnect; what it reports is in the other tables"),
	note(Disposable, "command_receipts", "stops a client's retry from running twice"),
	note(Disposable, "effect_outbox", "work this daemon has yet to do for its own provider sessions"),
	note(Disposable, "pool_quotas", "last known usage limits, asked again from the provider"),
	note(Disposable, "crew_captains", "what a crew thread's machine knows of a Captain elsewhere; the hub sends it again from crew_links"),
	note(Disposable, "pool_affinity", "which account a session used last"),

	note(Machine, "hosts", "the machines this daemon is connected to"),
	note(Machine, "sandbox_instances", "the sandboxes this daemon has started"),
	note(Machine, "deleted_machines", "the sandboxes that are gone; their chats are in the hub's copies"),
	note(Machine, "launches", "progress of the hub starting a thread on another host"),
	note(Machine, "subagent_peers", "how this daemon reaches a subagent on another host"),
	note(Machine, "access_choices", "when the user last chose the access of a thread on another host, to tell which answers to its plans are older"),
	note(Machine, "remote_tokens", "pairing"),
	note(Machine, "pairing_codes", "pairing"),
	note(Machine, "push_devices", "the phones that this hub sends notifications to; each registers again as it connects"),
	note(Machine, "push_outbox", "notifications on their way to those phones, for an hour at most"),
	note(Machine, "schema_migrations", "which migrations this database has"),
}

// Files lists every name that Nova puts directly in the data directory, for
// both the daemon and the desktop app that shares it.
//
// There is no single place that creates these files, so the tests can't be as
// strict as they are for tables. TestFilesAreListed finds names that are passed
// right after a data directory in Go code, as in filepath.Join(dataDir, "x"),
// or after its default name in a home folder, and TestSandboxVanishes looks at what a sandbox really wrote. A path that is
// built in another way, in code that the kill test doesn't run, gets past both.
// Files outside the data directory, such as a provider's own sessions in
// ~/.claude, are not covered.
var Files = []Entry{
	note(Machine, "closed.json", "when a sandbox closed for deletion may run again"),
	note(Machine, "pending-deletes", "provider deletions this hub still needs to check"),
	e(HubOwned, "drive", "drive"),
	e(HubOwned, "memory", "memories"),
	e(HubOwned, "skills", "skills"),
	e(HubOwned, "removed-skills", "skills"),
	e(HubOwned, "secrets", "secrets"),
	e(HubOwned, "account-pool", "provider accounts"),

	e(Produced, "blobs", "attachments", "drive"),
	e(Produced, "attachments", "attachments"),
	e(Produced, "visuals", "visuals"),
	e(Produced, "html-artifacts", "visuals"),
	e(Produced, "artifacts", "artifacts"),
	e(Produced, "journals", "tool output"),
	e(Produced, "snapshots", "diffs"),

	e(Code, "worktrees", "commits", "uncommitted changes"),
	e(Code, "clones", "commits", "uncommitted changes"),
	e(Code, "scratch", "uncommitted changes"),
	e(Code, "worktree-archives", "uncommitted changes"),

	note(Disposable, "nova.sqlite-wal", "part of nova.sqlite"),
	note(Disposable, "nova.sqlite-shm", "part of nova.sqlite"),
	note(Disposable, "hub-rules.json", "what the hub last said that Claude Code may not do or asks for first; it says so again before each turn"),
	note(Disposable, "worktree-folders.json", "where checkouts are on this disk"),
	note(Disposable, "mcp-configs", "written again for each session"),
	note(Disposable, "run-skills", "written again for each session"),
	note(Disposable, "bin", "installed tools"),
	note(Disposable, "provider-models-cache.json", "cache"),
	note(Disposable, "provider-rate-limits.json", "cache"),
	note(Disposable, "cli-updates.json", "cache"),
	note(Disposable, "client-models-cache.json", "the app's cache of a hub"),
	note(Disposable, "client-cache.sqlite", "the app's cache of a hub"),
	note(Disposable, "github", "git settings and gh wrapper of a sandbox, written again by its daemon; never holds a login"),
	note(Disposable, "daemon.lock", "held while the daemon runs"),
	note(Disposable, "daemon.json", "address of the running daemon"),
	note(Disposable, "novad.sock", "socket of the running daemon"),
	note(Disposable, "novad.log", "log of a daemon that was started by the sandbox bootstrap"),
	note(Disposable, "daemon-stderr.log", "log of a daemon that was started by the app"),

	note(Machine, "client-drafts.json", "what the app's composers hold on this machine"),
	note(Machine, "client-unsent.json", "messages of the app on this machine that wait for their hub"),
	note(Machine, "client-unsent.lock", "held by the app that sends them"),
	note(Machine, "nova.sqlite", "each of its tables has its own class in Tables"),
	note(Machine, "backups", "copies of nova.sqlite that scripts/update.sh made on the hub's machine"),
	note(Machine, "start-options", "how scripts/start.sh started the hub, for scripts/update.sh"),
	note(Machine, "host-id", "identity of this daemon"),
	note(Machine, "ipc-token", "access to this daemon"),
	note(Machine, "ipc-token-agent", "access to this daemon"),
	note(Machine, "remote-token", "access to this daemon"),
	note(Machine, "remote-token.new", "the next remote-token, until the sandbox bootstrap has stopped the old daemon"),
	note(Machine, "novad-starts", "the token and the result of each start by the sandbox bootstrap, and a lock"),
	note(Machine, "host-secrets.json", "how the hub signs in to its hosts"),
	note(Machine, "sandbox-secrets.json", "the hub's sandbox provider login, which a sandbox never gets"),
	note(Machine, "push-secrets.json", "the key that the hub sends notifications to phones with, which a sandbox never gets"),
	note(Machine, "sandbox-auth", "the Antigravity login of this computer's Docker sandboxes"),
	note(Machine, "hubs.json", "the hubs that the app on this computer connects to"),
	note(Machine, "hub-secrets.json", "the hubs that the app on this computer connects to"),
}

// Find returns the entry called name.
func Find(list []Entry, name string) (Entry, bool) {
	for _, x := range list {
		if x.Name == name {
			return x, true
		}
	}
	return Entry{}, false
}

// Durable returns the class of everything named in Entry.Data. For data that
// is stored in more than one place it is the class of the first one, with
// tables before files.
func Durable() map[string]Class {
	out := map[string]Class{}
	for _, list := range [][]Entry{Tables, Files} {
		for _, x := range list {
			for _, d := range x.Data {
				if _, ok := out[d]; !ok {
					out[d] = x.Class
				}
			}
		}
	}
	return out
}

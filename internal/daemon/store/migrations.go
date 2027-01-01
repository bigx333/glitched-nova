package store

import (
	"context"
	"fmt"
	"sort"

	"github.com/egoist/mygo/plugins/sqlite"
)

// Migration is an immutable, append-only SQLite schema migration.
type Migration struct {
	Version            int
	Name               string
	DisableForeignKeys bool
	Statements         []string
}

var schemaMigrations = []Migration{
	{
		Version: 1,
		Name:    "initial_nova_schema",
		Statements: []string{
			// --- Projects, Repos, Setups, Env Vars, Worktrees ---
			`CREATE TABLE IF NOT EXISTS projects (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				code TEXT NOT NULL DEFAULT '',
				description TEXT NOT NULL DEFAULT '',
				root_path TEXT NOT NULL UNIQUE,
				repo_identity TEXT NOT NULL DEFAULT '',
				default_branch TEXT NOT NULL DEFAULT '',
				icon TEXT NOT NULL DEFAULT '',
				color TEXT NOT NULL DEFAULT '',
				logo_path TEXT NOT NULL DEFAULT '',
				archived_at INTEGER,
				last_touched_at INTEGER,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_projects_archived_updated ON projects(archived_at, updated_at DESC)`,

			`CREATE TABLE IF NOT EXISTS project_repos (
				id TEXT PRIMARY KEY,
				project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
				name TEXT NOT NULL,
				repo_full_name TEXT NOT NULL DEFAULT '',
				local_path TEXT NOT NULL,
				remote_url TEXT NOT NULL DEFAULT '',
				base_branch TEXT NOT NULL DEFAULT '',
				mode TEXT NOT NULL DEFAULT 'worktree',
				position INTEGER NOT NULL DEFAULT 0
			)`,
			`CREATE INDEX IF NOT EXISTS idx_project_repos_project ON project_repos(project_id, position ASC)`,

			`CREATE TABLE IF NOT EXISTS project_setups (
				project_id TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
				version INTEGER NOT NULL DEFAULT 1,
				hooks_json TEXT NOT NULL DEFAULT '[]',
				install_script TEXT NOT NULL DEFAULT '',
				run_script TEXT NOT NULL DEFAULT '',
				last_status TEXT NOT NULL DEFAULT 'idle',
				last_log TEXT NOT NULL DEFAULT '',
				last_run_at INTEGER,
				updated_at INTEGER NOT NULL
			)`,

			`CREATE TABLE IF NOT EXISTS env_vars (
				id TEXT PRIMARY KEY,
				scope TEXT NOT NULL,
				scope_id TEXT NOT NULL DEFAULT '',
				key TEXT NOT NULL,
				value TEXT NOT NULL DEFAULT '',
				secret INTEGER NOT NULL DEFAULT 0,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL,
				UNIQUE(scope, scope_id, key)
			)`,
			`CREATE INDEX IF NOT EXISTS idx_env_vars_scope ON env_vars(scope, scope_id)`,

			`CREATE TABLE IF NOT EXISTS worktrees (
				id TEXT PRIMARY KEY,
				project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
				thread_id TEXT NOT NULL DEFAULT '',
				name TEXT NOT NULL,
				path TEXT NOT NULL UNIQUE,
				repo_path TEXT NOT NULL,
				branch TEXT NOT NULL,
				base_branch TEXT NOT NULL DEFAULT '',
				head_sha TEXT NOT NULL DEFAULT '',
				dirty INTEGER NOT NULL DEFAULT 0,
				disk_bytes INTEGER NOT NULL DEFAULT 0,
				archived_at INTEGER,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_worktrees_project ON worktrees(project_id, archived_at)`,

			// --- Folders & Tags ---
			`CREATE TABLE IF NOT EXISTS folders (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				icon TEXT NOT NULL DEFAULT '',
				color TEXT NOT NULL DEFAULT '',
				position INTEGER NOT NULL DEFAULT 0,
				collapsed INTEGER NOT NULL DEFAULT 0,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_folders_position ON folders(position ASC)`,

			`CREATE TABLE IF NOT EXISTS tags (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL UNIQUE,
				color TEXT NOT NULL DEFAULT '',
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,

			// --- Threads, Runs, Messages, Turn Items, Requests, Queue, Checkpoints, Turn Diffs ---
			`CREATE TABLE IF NOT EXISTS threads (
				id TEXT PRIMARY KEY,
				code TEXT NOT NULL DEFAULT '',
				kind TEXT NOT NULL DEFAULT 'thread',
				project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
				parent_thread_id TEXT REFERENCES threads(id) ON DELETE SET NULL,
				captain_id TEXT REFERENCES threads(id) ON DELETE SET NULL,
				automation_id TEXT NOT NULL DEFAULT '',
				title TEXT NOT NULL DEFAULT '',
				title_custom INTEGER NOT NULL DEFAULT 0,
				captain_meta_json TEXT,
				folder_id TEXT REFERENCES folders(id) ON DELETE SET NULL,
				pinned INTEGER NOT NULL DEFAULT 0,
				settled INTEGER NOT NULL DEFAULT 0,
				archived INTEGER NOT NULL DEFAULT 0,
				unread_count INTEGER NOT NULL DEFAULT 0,
				needs_attention INTEGER NOT NULL DEFAULT 0,
				status TEXT NOT NULL DEFAULT 'idle',
				active_run_id TEXT NOT NULL DEFAULT '',
				provider_id TEXT NOT NULL DEFAULT '',
				model_id TEXT NOT NULL DEFAULT '',
				effort TEXT NOT NULL DEFAULT '',
				permission_mode TEXT NOT NULL DEFAULT '',
				worktree_path TEXT NOT NULL DEFAULT '',
				worktree_mode TEXT NOT NULL DEFAULT '',
				branch TEXT NOT NULL DEFAULT '',
				diff_stat_json TEXT,
				context_usage_json TEXT,
				todos_json TEXT,
				pane_layout_json TEXT,
				last_message_at INTEGER,
				archived_at INTEGER,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_threads_project ON threads(project_id, archived, updated_at DESC)`,
			`CREATE INDEX IF NOT EXISTS idx_threads_folder ON threads(folder_id, archived)`,
			`CREATE INDEX IF NOT EXISTS idx_threads_captain ON threads(captain_id, archived)`,
			`CREATE INDEX IF NOT EXISTS idx_threads_parent ON threads(parent_thread_id)`,
			`CREATE INDEX IF NOT EXISTS idx_threads_kind_archived ON threads(kind, archived, pinned DESC, updated_at DESC)`,

			`CREATE TABLE IF NOT EXISTS folder_items (
				folder_id TEXT NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
				thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
				position INTEGER NOT NULL DEFAULT 0,
				PRIMARY KEY (folder_id, thread_id)
			)`,
			`CREATE INDEX IF NOT EXISTS idx_folder_items_order ON folder_items(folder_id, position ASC)`,

			`CREATE TABLE IF NOT EXISTS thread_tags (
				thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
				tag_id TEXT NOT NULL REFERENCES tags(id) ON DELETE CASCADE,
				created_at INTEGER NOT NULL,
				PRIMARY KEY (thread_id, tag_id)
			)`,
			`CREATE INDEX IF NOT EXISTS idx_thread_tags_tag ON thread_tags(tag_id, thread_id)`,

			`CREATE TABLE IF NOT EXISTS runs (
				id TEXT PRIMARY KEY,
				thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
				ordinal INTEGER NOT NULL DEFAULT 1,
				provider_id TEXT NOT NULL DEFAULT '',
				provider_session_id TEXT NOT NULL DEFAULT '',
				model_id TEXT NOT NULL DEFAULT '',
				status TEXT NOT NULL DEFAULT 'starting',
				error TEXT NOT NULL DEFAULT '',
				usage_json TEXT,
				started_at INTEGER NOT NULL,
				completed_at INTEGER
			)`,
			`CREATE INDEX IF NOT EXISTS idx_runs_thread ON runs(thread_id, ordinal ASC)`,
			`CREATE INDEX IF NOT EXISTS idx_runs_status ON runs(status)`,

			`CREATE TABLE IF NOT EXISTS messages (
				id TEXT PRIMARY KEY,
				thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
				run_id TEXT NOT NULL DEFAULT '',
				role TEXT NOT NULL,
				status TEXT NOT NULL DEFAULT 'complete',
				text TEXT NOT NULL DEFAULT '',
				reasoning TEXT NOT NULL DEFAULT '',
				parts_json TEXT,
				attachments_json TEXT,
				parent_id TEXT NOT NULL DEFAULT '',
				edit_of_message_id TEXT NOT NULL DEFAULT '',
				version_group_id TEXT NOT NULL DEFAULT '',
				version_index INTEGER NOT NULL DEFAULT 1,
				is_active INTEGER NOT NULL DEFAULT 1,
				branch_id TEXT NOT NULL DEFAULT '',
				model_id TEXT NOT NULL DEFAULT '',
				usage_json TEXT,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_messages_thread_active ON messages(thread_id, is_active, created_at ASC)`,
			`CREATE INDEX IF NOT EXISTS idx_messages_version_group ON messages(thread_id, version_group_id, version_index ASC)`,
			`CREATE INDEX IF NOT EXISTS idx_messages_parent ON messages(thread_id, parent_id)`,

			`CREATE TABLE IF NOT EXISTS turn_items (
				id TEXT PRIMARY KEY,
				thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
				run_id TEXT NOT NULL DEFAULT '',
				message_id TEXT NOT NULL DEFAULT '',
				ordinal INTEGER NOT NULL DEFAULT 0,
				kind TEXT NOT NULL,
				phase TEXT NOT NULL DEFAULT 'forming',
				tool_call_id TEXT NOT NULL DEFAULT '',
				tool_name TEXT NOT NULL DEFAULT '',
				title TEXT NOT NULL DEFAULT '',
				input_summary TEXT NOT NULL DEFAULT '',
				output_preview TEXT NOT NULL DEFAULT '',
				touched_paths_json TEXT,
				sub_thread_id TEXT NOT NULL DEFAULT '',
				exit_code INTEGER,
				duration_ms INTEGER NOT NULL DEFAULT 0,
				error TEXT NOT NULL DEFAULT '',
				journal_offset INTEGER NOT NULL DEFAULT 0,
				journal_length INTEGER NOT NULL DEFAULT 0,
				meta_json TEXT,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_turn_items_thread_run ON turn_items(thread_id, run_id, ordinal ASC)`,

			`CREATE TABLE IF NOT EXISTS runtime_requests (
				id TEXT PRIMARY KEY,
				thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
				run_id TEXT NOT NULL DEFAULT '',
				tool_call_id TEXT NOT NULL DEFAULT '',
				kind TEXT NOT NULL,
				status TEXT NOT NULL DEFAULT 'pending',
				title TEXT NOT NULL DEFAULT '',
				description TEXT NOT NULL DEFAULT '',
				tool_name TEXT NOT NULL DEFAULT '',
				command TEXT NOT NULL DEFAULT '',
				target_path TEXT NOT NULL DEFAULT '',
				questions_json TEXT,
				env_fields_json TEXT,
				resolution_json TEXT,
				created_at INTEGER NOT NULL,
				resolved_at INTEGER
			)`,
			`CREATE INDEX IF NOT EXISTS idx_runtime_requests_thread_status ON runtime_requests(thread_id, status, created_at ASC)`,

			`CREATE TABLE IF NOT EXISTS queued_messages (
				id TEXT PRIMARY KEY,
				thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
				text TEXT NOT NULL,
				attachments_json TEXT,
				mode TEXT NOT NULL DEFAULT 'queue',
				position INTEGER NOT NULL DEFAULT 0,
				created_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_queued_messages_thread ON queued_messages(thread_id, position ASC, created_at ASC)`,

			`CREATE TABLE IF NOT EXISTS checkpoints (
				id TEXT PRIMARY KEY,
				thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
				run_id TEXT NOT NULL DEFAULT '',
				turn_index INTEGER NOT NULL DEFAULT 0,
				tree_sha TEXT NOT NULL,
				base_sha TEXT NOT NULL DEFAULT '',
				store_path TEXT NOT NULL DEFAULT '',
				stats_json TEXT,
				created_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_checkpoints_thread ON checkpoints(thread_id, turn_index ASC)`,

			`CREATE TABLE IF NOT EXISTS turn_diffs (
				id TEXT PRIMARY KEY,
				thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
				turn_index INTEGER NOT NULL DEFAULT 0,
				run_id TEXT NOT NULL DEFAULT '',
				checkpoint_id TEXT NOT NULL DEFAULT '',
				from_sha TEXT NOT NULL DEFAULT '',
				to_sha TEXT NOT NULL DEFAULT '',
				summary TEXT NOT NULL DEFAULT '',
				stats_json TEXT NOT NULL DEFAULT '{}',
				changed_paths_json TEXT,
				created_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_turn_diffs_thread ON turn_diffs(thread_id, turn_index ASC)`,

			// --- Issues (Linear-style Local Issue Tracker) ---
			`CREATE TABLE IF NOT EXISTS issue_states (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				category TEXT NOT NULL,
				color TEXT NOT NULL DEFAULT '',
				position INTEGER NOT NULL DEFAULT 0,
				is_default INTEGER NOT NULL DEFAULT 0
			)`,
			`CREATE INDEX IF NOT EXISTS idx_issue_states_position ON issue_states(position ASC)`,

			`CREATE TABLE IF NOT EXISTS issue_labels (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL UNIQUE,
				color TEXT NOT NULL DEFAULT ''
			)`,

			`CREATE TABLE IF NOT EXISTS issues (
				id TEXT PRIMARY KEY,
				code TEXT NOT NULL UNIQUE,
				number INTEGER NOT NULL,
				project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
				captain_id TEXT REFERENCES threads(id) ON DELETE SET NULL,
				title TEXT NOT NULL,
				description TEXT NOT NULL DEFAULT '',
				state_id TEXT NOT NULL REFERENCES issue_states(id),
				priority INTEGER NOT NULL DEFAULT 0,
				assignee TEXT NOT NULL DEFAULT '',
				position INTEGER NOT NULL DEFAULT 0,
				due_date INTEGER,
				unread INTEGER NOT NULL DEFAULT 0,
				archived_at INTEGER,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_issues_state_pos ON issues(state_id, position ASC)`,
			`CREATE INDEX IF NOT EXISTS idx_issues_project ON issues(project_id, archived_at)`,
			`CREATE INDEX IF NOT EXISTS idx_issues_captain ON issues(captain_id, archived_at)`,

			`CREATE TABLE IF NOT EXISTS issue_label_assignments (
				issue_id TEXT NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
				label_id TEXT NOT NULL REFERENCES issue_labels(id) ON DELETE CASCADE,
				PRIMARY KEY (issue_id, label_id)
			)`,
			`CREATE INDEX IF NOT EXISTS idx_issue_label_assign_label ON issue_label_assignments(label_id, issue_id)`,

			`CREATE TABLE IF NOT EXISTS issue_comments (
				id TEXT PRIMARY KEY,
				issue_id TEXT NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
				author TEXT NOT NULL DEFAULT '',
				body TEXT NOT NULL,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_issue_comments_issue ON issue_comments(issue_id, created_at ASC)`,

			`CREATE TABLE IF NOT EXISTS issue_relations (
				id TEXT PRIMARY KEY,
				issue_id TEXT NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
				target_issue_id TEXT NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
				kind TEXT NOT NULL,
				created_at INTEGER NOT NULL,
				UNIQUE(issue_id, target_issue_id, kind)
			)`,
			`CREATE INDEX IF NOT EXISTS idx_issue_relations_issue ON issue_relations(issue_id)`,

			`CREATE TABLE IF NOT EXISTS issue_links (
				id TEXT PRIMARY KEY,
				issue_id TEXT NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
				kind TEXT NOT NULL,
				target TEXT NOT NULL,
				created_at INTEGER NOT NULL,
				UNIQUE(issue_id, kind, target)
			)`,
			`CREATE INDEX IF NOT EXISTS idx_issue_links_issue ON issue_links(issue_id, kind)`,

			// --- Automations ---
			`CREATE TABLE IF NOT EXISTS automations (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				description TEXT NOT NULL DEFAULT '',
				project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
				prompt TEXT NOT NULL,
				cron_expr TEXT NOT NULL DEFAULT '',
				timezone TEXT NOT NULL DEFAULT '',
				enabled INTEGER NOT NULL DEFAULT 1,
				provider_id TEXT NOT NULL DEFAULT '',
				model_id TEXT NOT NULL DEFAULT '',
				effort TEXT NOT NULL DEFAULT '',
				volume_id TEXT NOT NULL DEFAULT '',
				next_run_at INTEGER,
				last_run_at INTEGER,
				last_run_status TEXT NOT NULL DEFAULT '',
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_automations_enabled_next ON automations(enabled, next_run_at)`,

			`CREATE TABLE IF NOT EXISTS automation_runs (
				id TEXT PRIMARY KEY,
				automation_id TEXT NOT NULL REFERENCES automations(id) ON DELETE CASCADE,
				thread_id TEXT NOT NULL DEFAULT '',
				trigger TEXT NOT NULL DEFAULT 'manual',
				status TEXT NOT NULL DEFAULT 'pending',
				error TEXT NOT NULL DEFAULT '',
				started_at INTEGER NOT NULL,
				finished_at INTEGER
			)`,
			`CREATE INDEX IF NOT EXISTS idx_automation_runs_auto ON automation_runs(automation_id, started_at DESC)`,

			// --- Drive Volumes & Attachments ---
			`CREATE TABLE IF NOT EXISTS drive_volumes (
				id TEXT PRIMARY KEY,
				scope TEXT NOT NULL,
				scope_id TEXT NOT NULL DEFAULT '',
				name TEXT NOT NULL,
				current_version INTEGER NOT NULL DEFAULT 0,
				file_count INTEGER NOT NULL DEFAULT 0,
				total_bytes INTEGER NOT NULL DEFAULT 0,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_drive_volumes_scope ON drive_volumes(scope, scope_id)`,

			`CREATE TABLE IF NOT EXISTS drive_entries (
				volume_id TEXT NOT NULL REFERENCES drive_volumes(id) ON DELETE CASCADE,
				path TEXT NOT NULL,
				is_dir INTEGER NOT NULL DEFAULT 0,
				size INTEGER NOT NULL DEFAULT 0,
				sha256 TEXT NOT NULL DEFAULT '',
				mime_type TEXT NOT NULL DEFAULT '',
				content BLOB,
				updated_at INTEGER NOT NULL,
				PRIMARY KEY (volume_id, path)
			)`,

			`CREATE TABLE IF NOT EXISTS drive_versions (
				id TEXT PRIMARY KEY,
				volume_id TEXT NOT NULL REFERENCES drive_volumes(id) ON DELETE CASCADE,
				version INTEGER NOT NULL,
				message TEXT NOT NULL DEFAULT '',
				file_count INTEGER NOT NULL DEFAULT 0,
				snapshot_json TEXT NOT NULL DEFAULT '[]',
				created_at INTEGER NOT NULL,
				UNIQUE(volume_id, version)
			)`,
			`CREATE INDEX IF NOT EXISTS idx_drive_versions_vol ON drive_versions(volume_id, version DESC)`,

			`CREATE TABLE IF NOT EXISTS attachments (
				id TEXT PRIMARY KEY,
				thread_id TEXT NOT NULL DEFAULT '',
				filename TEXT NOT NULL,
				mime_type TEXT NOT NULL DEFAULT '',
				size INTEGER NOT NULL DEFAULT 0,
				sha256 TEXT NOT NULL DEFAULT '',
				local_path TEXT NOT NULL DEFAULT '',
				url TEXT NOT NULL DEFAULT '',
				width INTEGER NOT NULL DEFAULT 0,
				height INTEGER NOT NULL DEFAULT 0,
				created_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_attachments_thread ON attachments(thread_id, created_at ASC)`,

			// --- Memory, Skills, MCP Servers, Settings, Usage Ledger, Notifications ---
			`CREATE TABLE IF NOT EXISTS memory_topics (
				id TEXT PRIMARY KEY,
				scope TEXT NOT NULL,
				project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
				file TEXT NOT NULL,
				title TEXT NOT NULL,
				description TEXT NOT NULL DEFAULT '',
				body TEXT NOT NULL DEFAULT '',
				source_thread_id TEXT NOT NULL DEFAULT '',
				forgotten INTEGER NOT NULL DEFAULT 0,
				forgotten_at INTEGER,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_memory_scope_project ON memory_topics(scope, project_id, forgotten)`,

			`CREATE TABLE IF NOT EXISTS skills (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				description TEXT NOT NULL DEFAULT '',
				scope TEXT NOT NULL DEFAULT 'global',
				project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
				source_path TEXT NOT NULL DEFAULT '',
				globs_json TEXT NOT NULL DEFAULT '[]',
				always_apply INTEGER NOT NULL DEFAULT 0,
				enabled INTEGER NOT NULL DEFAULT 1,
				content TEXT NOT NULL DEFAULT '',
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_skills_scope_project ON skills(scope, project_id)`,

			`CREATE TABLE IF NOT EXISTS mcp_servers (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				scope TEXT NOT NULL DEFAULT 'global',
				project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
				transport TEXT NOT NULL DEFAULT 'stdio',
				command TEXT NOT NULL DEFAULT '',
				args_json TEXT NOT NULL DEFAULT '[]',
				cwd TEXT NOT NULL DEFAULT '',
				env_json TEXT NOT NULL DEFAULT '{}',
				url TEXT NOT NULL DEFAULT '',
				headers_json TEXT NOT NULL DEFAULT '{}',
				enabled INTEGER NOT NULL DEFAULT 1,
				status TEXT NOT NULL DEFAULT 'disconnected',
				last_error TEXT NOT NULL DEFAULT '',
				instructions TEXT NOT NULL DEFAULT '',
				tools_json TEXT NOT NULL DEFAULT '[]',
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_mcp_servers_scope_project ON mcp_servers(scope, project_id)`,

			`CREATE TABLE IF NOT EXISTS settings (
				key TEXT PRIMARY KEY,
				value_json TEXT NOT NULL,
				updated_at INTEGER NOT NULL
			)`,

			`CREATE TABLE IF NOT EXISTS usage_ledger (
				id TEXT PRIMARY KEY,
				thread_id TEXT NOT NULL DEFAULT '',
				run_id TEXT NOT NULL DEFAULT '',
				project_id TEXT NOT NULL DEFAULT '',
				provider_id TEXT NOT NULL DEFAULT '',
				model_id TEXT NOT NULL DEFAULT '',
				input_tokens INTEGER NOT NULL DEFAULT 0,
				output_tokens INTEGER NOT NULL DEFAULT 0,
				cache_read_tokens INTEGER NOT NULL DEFAULT 0,
				cache_write_tokens INTEGER NOT NULL DEFAULT 0,
				reasoning_tokens INTEGER NOT NULL DEFAULT 0,
				total_tokens INTEGER NOT NULL DEFAULT 0,
				estimated_cost_usd REAL NOT NULL DEFAULT 0,
				recorded_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_usage_ledger_recorded ON usage_ledger(recorded_at DESC)`,
			`CREATE INDEX IF NOT EXISTS idx_usage_ledger_project ON usage_ledger(project_id, recorded_at DESC)`,
			`CREATE INDEX IF NOT EXISTS idx_usage_ledger_thread ON usage_ledger(thread_id, recorded_at DESC)`,

			`CREATE TABLE IF NOT EXISTS notifications (
				id TEXT PRIMARY KEY,
				kind TEXT NOT NULL DEFAULT 'info',
				title TEXT NOT NULL,
				body TEXT NOT NULL DEFAULT '',
				thread_id TEXT NOT NULL DEFAULT '',
				issue_id TEXT NOT NULL DEFAULT '',
				pull_id TEXT NOT NULL DEFAULT '',
				read INTEGER NOT NULL DEFAULT 0,
				created_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_notifications_read_created ON notifications(read, created_at DESC)`,

			// --- Orchestration Event Log, Idempotent Command Receipts & Durable Effect Outbox ---
			`CREATE TABLE IF NOT EXISTS events (
				seq INTEGER PRIMARY KEY AUTOINCREMENT,
				thread_id TEXT NOT NULL DEFAULT '',
				run_id TEXT NOT NULL DEFAULT '',
				event_type TEXT NOT NULL,
				payload_json TEXT NOT NULL DEFAULT '{}',
				occurred_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_events_thread_seq ON events(thread_id, seq ASC)`,
			`CREATE INDEX IF NOT EXISTS idx_events_occurred ON events(occurred_at ASC)`,

			`CREATE TABLE IF NOT EXISTS command_receipts (
				command_id TEXT PRIMARY KEY,
				thread_id TEXT NOT NULL DEFAULT '',
				command_type TEXT NOT NULL,
				result_seq INTEGER NOT NULL DEFAULT 0,
				status TEXT NOT NULL DEFAULT 'accepted',
				error TEXT NOT NULL DEFAULT '',
				accepted_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_command_receipts_thread ON command_receipts(thread_id, accepted_at DESC)`,

			`CREATE TABLE IF NOT EXISTS effect_outbox (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				thread_id TEXT NOT NULL DEFAULT '',
				kind TEXT NOT NULL,
				payload_json TEXT NOT NULL DEFAULT '{}',
				replay_safe INTEGER NOT NULL DEFAULT 0,
				attempts INTEGER NOT NULL DEFAULT 0,
				max_attempts INTEGER NOT NULL DEFAULT 5,
				status TEXT NOT NULL DEFAULT 'pending',
				last_error TEXT NOT NULL DEFAULT '',
				created_at INTEGER NOT NULL,
				available_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_effect_outbox_claim ON effect_outbox(status, available_at ASC, id ASC)`,
			`CREATE INDEX IF NOT EXISTS idx_effect_outbox_thread ON effect_outbox(thread_id, status, available_at ASC)`,
		},
	},
	{
		Version: 2,
		Name:    "seed_default_issue_states",
		Statements: []string{
			`INSERT OR IGNORE INTO issue_states (id, name, category, color, position, is_default) VALUES
				('state_backlog',     'Backlog',     'backlog',   '#8b949e', 0, 0),
				('state_todo',        'Todo',        'unstarted', '#6e7681', 1, 1),
				('state_in_progress', 'In Progress', 'started',   '#d29922', 2, 0),
				('state_in_review',   'In Review',   'started',   '#a371f7', 3, 0),
				('state_done',        'Done',        'completed', '#3fb950', 4, 0),
				('state_canceled',    'Canceled',    'canceled',  '#f85149', 5, 0)`,
		},
	},
	{
		Version: 3,
		Name:    "multihost_and_sandboxes",
		Statements: []string{
			`CREATE TABLE IF NOT EXISTS hosts (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				kind TEXT NOT NULL DEFAULT 'machine',
				transport TEXT NOT NULL DEFAULT 'direct',
				status TEXT NOT NULL DEFAULT 'offline',
				is_local INTEGER NOT NULL DEFAULT 0,
				address TEXT NOT NULL DEFAULT '',
				http_url TEXT NOT NULL DEFAULT '',
				ws_url TEXT NOT NULL DEFAULT '',
				tls_required INTEGER NOT NULL DEFAULT 0,
				token_header TEXT NOT NULL DEFAULT '',
				extra_headers_json TEXT,
				ssh_json TEXT,
				sandbox_json TEXT,
				enabled INTEGER NOT NULL DEFAULT 1,
				has_token INTEGER NOT NULL DEFAULT 0,
				platform TEXT NOT NULL DEFAULT '',
				arch TEXT NOT NULL DEFAULT '',
				hostname TEXT NOT NULL DEFAULT '',
				version TEXT NOT NULL DEFAULT '',
				build_id TEXT NOT NULL DEFAULT '',
				protocol_version INTEGER NOT NULL DEFAULT 0,
				capabilities_json TEXT,
				latency_ms INTEGER NOT NULL DEFAULT 0,
				active_runs INTEGER NOT NULL DEFAULT 0,
				active_terminals INTEGER NOT NULL DEFAULT 0,
				last_error TEXT NOT NULL DEFAULT '',
				last_seen_at INTEGER,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_hosts_kind_enabled ON hosts(kind, enabled, name ASC)`,
			`CREATE INDEX IF NOT EXISTS idx_hosts_status ON hosts(status)`,

			`CREATE TABLE IF NOT EXISTS remote_tokens (
				id TEXT PRIMARY KEY,
				label TEXT NOT NULL,
				token_hash TEXT NOT NULL UNIQUE,
				scope TEXT NOT NULL DEFAULT 'full',
				created_at INTEGER NOT NULL,
				last_used_at INTEGER,
				revoked_at INTEGER
			)`,
			`CREATE INDEX IF NOT EXISTS idx_remote_tokens_hash ON remote_tokens(token_hash)`,

			`CREATE TABLE IF NOT EXISTS pairing_codes (
				code TEXT PRIMARY KEY,
				host_id TEXT NOT NULL DEFAULT '',
				label TEXT NOT NULL DEFAULT '',
				http_url TEXT NOT NULL DEFAULT '',
				ws_url TEXT NOT NULL DEFAULT '',
				expires_at INTEGER NOT NULL,
				redeemed_at INTEGER,
				created_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_pairing_codes_expires ON pairing_codes(expires_at)`,

			`CREATE TABLE IF NOT EXISTS sandbox_instances (
				id TEXT PRIMARY KEY,
				provider_id TEXT NOT NULL,
				host_id TEXT NOT NULL DEFAULT '',
				name TEXT NOT NULL DEFAULT '',
				state TEXT NOT NULL DEFAULT 'starting',
				size TEXT NOT NULL DEFAULT '',
				image TEXT NOT NULL DEFAULT '',
				snapshot_id TEXT NOT NULL DEFAULT '',
				platform TEXT NOT NULL DEFAULT '',
				arch TEXT NOT NULL DEFAULT '',
				work_dir TEXT NOT NULL DEFAULT '',
				desktop_url TEXT NOT NULL DEFAULT '',
				http_url TEXT NOT NULL DEFAULT '',
				ws_url TEXT NOT NULL DEFAULT '',
				labels_json TEXT,
				provider_meta_json TEXT,
				last_error TEXT NOT NULL DEFAULT '',
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_sandbox_instances_provider ON sandbox_instances(provider_id, state)`,
			`CREATE INDEX IF NOT EXISTS idx_sandbox_instances_host ON sandbox_instances(host_id)`,

			`ALTER TABLE projects ADD COLUMN host_id TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE threads ADD COLUMN host_id TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE worktrees ADD COLUMN host_id TEXT NOT NULL DEFAULT ''`,

			`CREATE INDEX IF NOT EXISTS idx_projects_host ON projects(host_id, archived_at, updated_at DESC)`,
			`CREATE INDEX IF NOT EXISTS idx_threads_host ON threads(host_id, archived, updated_at DESC)`,
			`CREATE INDEX IF NOT EXISTS idx_worktrees_host ON worktrees(host_id, archived_at)`,
		},
	},
	{
		Version: 4,
		Name:    "runtime_request_env_file",
		Statements: []string{
			`ALTER TABLE runtime_requests ADD COLUMN env_file TEXT NOT NULL DEFAULT ''`,
		},
	},
	{
		Version: 5,
		Name:    "thread_speed_and_disposition",
		Statements: []string{
			`ALTER TABLE threads ADD COLUMN speed TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE threads ADD COLUMN disposition TEXT NOT NULL DEFAULT 'open'`,
			`ALTER TABLE threads ADD COLUMN snoozed_until TEXT`,
			`ALTER TABLE threads ADD COLUMN cache_expires TEXT`,
			`ALTER TABLE threads ADD COLUMN last_turn_ended_at TEXT`,
			`UPDATE threads SET disposition = 'settled' WHERE settled = 1 AND disposition = 'open'`,
		},
	},
	{
		Version:            6,
		Name:               "projects_partial_unique_root_path",
		DisableForeignKeys: true,
		Statements: []string{
			`CREATE TABLE projects_new (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				code TEXT NOT NULL DEFAULT '',
				description TEXT NOT NULL DEFAULT '',
				root_path TEXT NOT NULL DEFAULT '',
				repo_identity TEXT NOT NULL DEFAULT '',
				default_branch TEXT NOT NULL DEFAULT '',
				icon TEXT NOT NULL DEFAULT '',
				color TEXT NOT NULL DEFAULT '',
				logo_path TEXT NOT NULL DEFAULT '',
				archived_at INTEGER,
				last_touched_at INTEGER,
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL,
				host_id TEXT NOT NULL DEFAULT ''
			)`,
			`INSERT INTO projects_new (id, name, code, description, root_path, repo_identity, default_branch, icon, color, logo_path, archived_at, last_touched_at, created_at, updated_at, host_id)
			 SELECT id, name, code, description, root_path, repo_identity, default_branch, icon, color, logo_path, archived_at, last_touched_at, created_at, updated_at, host_id FROM projects`,
			`DROP TABLE projects`,
			`ALTER TABLE projects_new RENAME TO projects`,
			`CREATE INDEX IF NOT EXISTS idx_projects_archived_updated ON projects(archived_at, updated_at DESC)`,
			`CREATE INDEX IF NOT EXISTS idx_projects_host ON projects(host_id, archived_at, updated_at DESC)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_projects_root_path_nonempty ON projects(root_path) WHERE root_path != ''`,
		},
	},
	{
		Version: 7,
		Name:    "automation_permission_mode",
		Statements: []string{
			`ALTER TABLE automations ADD COLUMN permission_mode TEXT NOT NULL DEFAULT ''`,
		},
	},
	{
		// Claude context usage stored before #110 has no limit and a used
		// count summed across each turn's API calls. Clear it, and any
		// unparseable value with it (json_extract would fail the migration
		// and so every Open); the next turn writes a real value and the UI
		// estimates until then.
		Version: 8,
		Name:    "clear_claude_context_usage_without_limit",
		Statements: []string{
			`UPDATE threads SET context_usage_json = NULL
			WHERE provider_id = 'claude'
			  AND context_usage_json IS NOT NULL
			  AND CASE WHEN json_valid(context_usage_json)
			      THEN COALESCE(json_extract(context_usage_json, '$.limitTokens'), 0) = 0
			      ELSE 1 END`,
		},
	},
	{
		Version: 9,
		Name:    "account_pool_tables",
		Statements: []string{
			`CREATE TABLE IF NOT EXISTS pool_accounts (
				id TEXT PRIMARY KEY,
				provider TEXT NOT NULL,
				kind TEXT NOT NULL,
				label TEXT NOT NULL,
				email TEXT,
				account_uuid TEXT,
				codex_account_id TEXT,
				subscription_type TEXT,
				rate_limit_tier TEXT,
				enabled INTEGER NOT NULL DEFAULT 1,
				priority INTEGER NOT NULL DEFAULT 0,
				created_at INTEGER NOT NULL,
				last_used_at INTEGER,
				last_used_host_id TEXT
			)`,
			`CREATE INDEX IF NOT EXISTS idx_pool_accounts_provider_priority ON pool_accounts(provider, priority, created_at)`,
			`CREATE TABLE IF NOT EXISTS pool_quotas (
				account_id TEXT PRIMARY KEY,
				five_hour_utilization REAL,
				five_hour_reset_at INTEGER,
				five_hour_status TEXT,
				seven_day_utilization REAL,
				seven_day_reset_at INTEGER,
				seven_day_status TEXT,
				representative_claim TEXT,
				family_weekly_json TEXT NOT NULL DEFAULT '{"fable":null,"sonnet":null,"opus":null,"haiku":null,"other":null}',
				limit_windows_json TEXT NOT NULL DEFAULT '[]',
				observed_at INTEGER,
				held_until INTEGER,
				error TEXT
			)`,
			`CREATE TABLE IF NOT EXISTS pool_affinity (
				affinity_key TEXT PRIMARY KEY,
				account_id TEXT NOT NULL,
				last_used_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_pool_affinity_last_used ON pool_affinity(last_used_at)`,
			`CREATE TABLE IF NOT EXISTS pool_active_account (
				provider TEXT PRIMARY KEY,
				account_id TEXT NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS pool_thread_bypass (
				thread_id TEXT PRIMARY KEY,
				created_at INTEGER NOT NULL
			)`,
		},
	},
	{
		Version: 10,
		Name:    "reply_actions_table",
		Statements: []string{
			`CREATE TABLE IF NOT EXISTS reply_actions (
				id TEXT PRIMARY KEY,
				thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
				message_id TEXT NOT NULL DEFAULT '',
				run_id TEXT NOT NULL DEFAULT '',
				ordinal INTEGER NOT NULL DEFAULT 0,
				label TEXT NOT NULL,
				prompt TEXT NOT NULL,
				target TEXT NOT NULL,
				model_id TEXT NOT NULL DEFAULT '',
				cwd TEXT NOT NULL DEFAULT '',
				state TEXT NOT NULL DEFAULT 'ready',
				started_thread_id TEXT NOT NULL DEFAULT '',
				started_at INTEGER,
				error TEXT NOT NULL DEFAULT '',
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_reply_actions_thread ON reply_actions(thread_id, created_at, ordinal)`,
			`CREATE INDEX IF NOT EXISTS idx_reply_actions_message ON reply_actions(message_id, ordinal)`,
		},
	},
	{
		Version: 11,
		Name:    "visual_artifacts",
		Statements: []string{
			`CREATE TABLE IF NOT EXISTS visual_artifacts (
				id TEXT PRIMARY KEY,
				thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
				run_id TEXT NOT NULL DEFAULT '',
				turn_item_id TEXT NOT NULL DEFAULT '',
				kind TEXT NOT NULL,
				version INTEGER NOT NULL DEFAULT 1,
				title TEXT NOT NULL,
				description TEXT NOT NULL DEFAULT '',
				width INTEGER NOT NULL DEFAULT 0,
				height INTEGER NOT NULL DEFAULT 0,
				content_type TEXT NOT NULL DEFAULT '',
				bytes INTEGER NOT NULL DEFAULT 0,
				sha256 TEXT NOT NULL DEFAULT '',
				storage_path TEXT NOT NULL DEFAULT '',
				ui_state_json TEXT NOT NULL DEFAULT '',
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_visual_artifacts_thread ON visual_artifacts(thread_id, created_at ASC)`,
		},
	},
	{
		Version: 12,
		Name:    "thread_artifacts",
		Statements: []string{
			`CREATE TABLE IF NOT EXISTS thread_artifacts (
				id TEXT PRIMARY KEY,
				thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
				project_id TEXT NOT NULL DEFAULT '',
				kind TEXT NOT NULL CHECK(kind IN ('screenshot','recording','file')),
				file_name TEXT NOT NULL,
				content_type TEXT NOT NULL,
				size_bytes INTEGER NOT NULL,
				duration_seconds REAL NOT NULL DEFAULT 0,
				sha256 TEXT NOT NULL,
				storage_path TEXT NOT NULL,
				source_path TEXT NOT NULL DEFAULT '',
				pr_number INTEGER NOT NULL DEFAULT 0,
				pr_url TEXT NOT NULL DEFAULT '',
				public_url TEXT NOT NULL DEFAULT '',
				status TEXT NOT NULL CHECK(status IN ('ready','uploading','uploaded','failed')),
				error TEXT NOT NULL DEFAULT '',
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL
			)`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_thread_artifacts_sha ON thread_artifacts(thread_id, sha256)`,
			`CREATE INDEX IF NOT EXISTS idx_thread_artifacts_pr ON thread_artifacts(project_id, pr_number)`,
			// Remember deleted captures so automatic scans do not resurrect them
			// or have to delete user-owned workspace files.
			`CREATE TABLE IF NOT EXISTS dismissed_artifacts (
				thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
				sha256 TEXT NOT NULL,
				PRIMARY KEY(thread_id, sha256)
			)`,
		},
	},
	{
		Version: 13,
		Name:    "pr_autopilot",
		Statements: []string{
			`CREATE TABLE IF NOT EXISTS pr_autopilot (
				thread_id TEXT PRIMARY KEY REFERENCES threads(id) ON DELETE CASCADE,
				project_id TEXT NOT NULL, enabled INTEGER NOT NULL,
				repo_full_name TEXT NOT NULL, pr_number INTEGER NOT NULL, pr_url TEXT NOT NULL,
				head_sha TEXT NOT NULL, head_branch TEXT NOT NULL,
				readiness_status TEXT NOT NULL, readiness_reason TEXT NOT NULL,
				needs_user INTEGER NOT NULL, pending_wake INTEGER NOT NULL, wake_generation INTEGER NOT NULL,
				handled_wake_keys_json TEXT NOT NULL, feedback_cursor TEXT NOT NULL,
				turns_on_head INTEGER NOT NULL, turns_head_sha TEXT NOT NULL, automatic_turns INTEGER NOT NULL,
				automatic_run_id TEXT NOT NULL, stopped_run_id TEXT NOT NULL,
				review_head_sha TEXT NOT NULL, review_status TEXT NOT NULL, review_attempts INTEGER NOT NULL,
				review_findings_json TEXT NOT NULL, review_updated_at INTEGER NOT NULL, auto_review_enabled INTEGER NOT NULL,
				mergeability_rechecks INTEGER NOT NULL, last_error TEXT NOT NULL, updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_pr_autopilot_enabled ON pr_autopilot(enabled, project_id)`,
		},
	},
	{
		Version: 14,
		Name:    "launches",
		Statements: []string{
			`CREATE TABLE IF NOT EXISTS launches (
				id TEXT PRIMARY KEY,
				launch_json TEXT NOT NULL,
				params_json TEXT NOT NULL
			)`,
		},
	},
	{
		Version: 15,
		Name:    "subagent_state_machine",
		Statements: []string{
			`ALTER TABLE threads ADD COLUMN subagent_report_turns INTEGER NOT NULL DEFAULT 0`,
			// Never reuse a positional reference, even after deleting the last child.
			`ALTER TABLE threads ADD COLUMN subagent_last_index INTEGER NOT NULL DEFAULT 0`,
			`CREATE TABLE subagent_states (
				thread_id TEXT PRIMARY KEY REFERENCES threads(id) ON DELETE CASCADE,
				parent_thread_id TEXT NOT NULL, path TEXT NOT NULL, prompt TEXT NOT NULL DEFAULT '',
				placement TEXT NOT NULL DEFAULT '', shared_workspace_thread_id TEXT NOT NULL DEFAULT '',
				stack_on_thread_id TEXT NOT NULL DEFAULT '', base_branch TEXT NOT NULL DEFAULT '',
				started_at INTEGER, rest_state TEXT NOT NULL DEFAULT '', deferred_report_at INTEGER,
				report_at INTEGER, report_run_id TEXT NOT NULL DEFAULT '', report_released_by_run_id TEXT NOT NULL DEFAULT '',
				report_status TEXT NOT NULL DEFAULT '', report_error TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL
			)`,
			`CREATE UNIQUE INDEX idx_subagent_path ON subagent_states(parent_thread_id,path)`,
			`CREATE INDEX idx_subagent_reports ON subagent_states(parent_thread_id,report_at)`,
			// Pin repository identity at placement and retain publication metadata
			// independently of PR autopilot, which need not be enabled.
			`CREATE TABLE subagent_publications (
				thread_id TEXT PRIMARY KEY REFERENCES subagent_states(thread_id) ON DELETE CASCADE,
				repo_full_name TEXT NOT NULL, pushed_sha TEXT NOT NULL DEFAULT '', pull_request_json TEXT
			)`,
			// An outbound child keeps a local routing and acknowledgement record.
			`CREATE TABLE subagent_peers (
				thread_id TEXT PRIMARY KEY REFERENCES subagent_states(thread_id) ON DELETE CASCADE,
				project_id TEXT NOT NULL DEFAULT '', active INTEGER NOT NULL DEFAULT 0,
				summary_json TEXT NOT NULL DEFAULT '',snippet TEXT NOT NULL DEFAULT '',observed_at INTEGER
			)`,
			// Adopt existing trees rooted at regular threads. Bare rows created by
			// older integrations after migration still use the legacy reactor.
			`WITH RECURSIVE numbered AS (
				SELECT t.id,t.parent_thread_id,t.created_at,t.updated_at,t.worktree_path,t.branch,
				ROW_NUMBER() OVER (PARTITION BY t.parent_thread_id ORDER BY t.created_at,t.id) AS n
				FROM threads t WHERE t.kind='subagent' AND t.captain_id IS NULL
			), paths(id,path) AS (
				SELECT n.id,CAST(n.n AS TEXT) FROM numbered n JOIN threads p ON p.id=n.parent_thread_id WHERE p.kind='thread' AND p.captain_id IS NULL
				UNION ALL
				SELECT n.id,paths.path||'.'||n.n FROM numbered n JOIN paths ON paths.id=n.parent_thread_id
			)
			INSERT INTO subagent_states(thread_id,parent_thread_id,path,placement,shared_workspace_thread_id,base_branch,started_at,rest_state,updated_at)
			SELECT n.id,n.parent_thread_id,paths.path,CASE WHEN w.id IS NULL THEN 'shared' ELSE 'fresh' END,
				CASE WHEN w.id IS NULL THEN n.parent_thread_id ELSE '' END,COALESCE(w.base_branch,''),n.created_at,
				CASE WHEN (SELECT status FROM runs WHERE thread_id=n.id ORDER BY ordinal DESC LIMIT 1)='completed' THEN 'done' ELSE 'idle' END,n.updated_at
			FROM numbered n JOIN paths ON paths.id=n.id LEFT JOIN worktrees w ON w.thread_id=n.id AND w.path=n.worktree_path`,
			`INSERT OR IGNORE INTO subagent_publications(thread_id,repo_full_name)
				SELECT s.thread_id, COALESCE((
					SELECT pr.repo_full_name FROM project_repos pr
					WHERE pr.project_id=t.project_id AND pr.repo_full_name<>'' AND w.repo_path IS NOT NULL AND pr.local_path=w.repo_path
					ORDER BY pr.position ASC, pr.id ASC LIMIT 1
				), '')
				FROM subagent_states s JOIN threads t ON t.id=s.thread_id
				LEFT JOIN worktrees w ON w.thread_id=t.id AND w.path=t.worktree_path
				WHERE s.placement='fresh'`,
			`UPDATE threads SET permission_mode='plan' WHERE id IN (SELECT thread_id FROM subagent_states WHERE placement='shared')`,
			`UPDATE threads SET subagent_last_index=(SELECT count(*) FROM subagent_states WHERE parent_thread_id=threads.id)
				WHERE id IN (SELECT parent_thread_id FROM subagent_states)`,
		},
	},
	{
		Version: 16,
		Name:    "remote_thread_replica",
		Statements: []string{
			`CREATE TABLE IF NOT EXISTS remote_threads_replica (
				thread_id TEXT PRIMARY KEY,
				host_id TEXT NOT NULL,
				parent_thread_id TEXT NOT NULL DEFAULT '',
				captain_id TEXT NOT NULL DEFAULT '',
				kind TEXT NOT NULL DEFAULT 'thread',
				title TEXT NOT NULL DEFAULT '',
				thread_json TEXT NOT NULL DEFAULT '{}',
				remote_has_more INTEGER NOT NULL DEFAULT 0,
				high_seq INTEGER NOT NULL DEFAULT 0,
				history_synced_at INTEGER NOT NULL DEFAULT 0,
				requests_json TEXT NOT NULL DEFAULT '[]',
				queue_json TEXT NOT NULL DEFAULT '[]',
				reply_actions_json TEXT NOT NULL DEFAULT '[]',
				updated_at INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_remote_threads_replica_host ON remote_threads_replica(host_id, updated_at DESC)`,
			`CREATE INDEX IF NOT EXISTS idx_remote_threads_replica_parent ON remote_threads_replica(parent_thread_id, updated_at DESC)`,
			`CREATE TABLE IF NOT EXISTS remote_messages_replica (
				thread_id TEXT NOT NULL,
				id TEXT NOT NULL,
				host_id TEXT NOT NULL,
				role TEXT NOT NULL DEFAULT '',
				text TEXT NOT NULL DEFAULT '',
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL,
				payload_json TEXT NOT NULL,
				PRIMARY KEY (thread_id, id)
			)`,
			`CREATE INDEX IF NOT EXISTS idx_remote_messages_replica_order ON remote_messages_replica(thread_id, created_at DESC, id DESC)`,
			`CREATE INDEX IF NOT EXISTS idx_remote_messages_replica_host ON remote_messages_replica(host_id)`,
			`CREATE TABLE IF NOT EXISTS remote_turn_items_replica (
				thread_id TEXT NOT NULL,
				id TEXT NOT NULL,
				host_id TEXT NOT NULL,
				created_at INTEGER NOT NULL,
				payload_json TEXT NOT NULL,
				PRIMARY KEY (thread_id, id)
			)`,
			`CREATE INDEX IF NOT EXISTS idx_remote_turn_items_replica_order ON remote_turn_items_replica(thread_id, created_at ASC, id ASC)`,
			`CREATE INDEX IF NOT EXISTS idx_remote_turn_items_replica_host ON remote_turn_items_replica(host_id)`,
		},
	},
	{
		// Changes nothing: messages from before the time it is applied may
		// miss the breaks between blocks of text; see joined_text.go.
		Version: joinedTextMigration,
		Name:    "text_block_breaks",
	},
	{
		// Where the answer to a card is on its way to the agent, see
		// card_answers.go. Cards from before owe nothing.
		Version: 18,
		Name:    "card_answer_delivery",
		Statements: []string{
			`ALTER TABLE runtime_requests ADD COLUMN answer_state TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE runtime_requests ADD COLUMN answer_via TEXT NOT NULL DEFAULT ''`,
			`CREATE INDEX IF NOT EXISTS idx_runtime_requests_answer ON runtime_requests(answer_state, thread_id) WHERE answer_state != ''`,
		},
	},
	{
		Version: 19,
		Name:    "remote_visuals_replica",
		// The hub's own copies of visuals published on other hosts. Unlike
		// visual_artifacts, their threads aren't in this database.
		Statements: []string{
			`CREATE TABLE IF NOT EXISTS remote_visuals_replica (
				thread_id TEXT NOT NULL,
				id TEXT NOT NULL,
				host_id TEXT NOT NULL,
				run_id TEXT NOT NULL DEFAULT '',
				turn_item_id TEXT NOT NULL DEFAULT '',
				kind TEXT NOT NULL,
				version INTEGER NOT NULL,
				title TEXT NOT NULL DEFAULT '',
				description TEXT NOT NULL DEFAULT '',
				width INTEGER NOT NULL DEFAULT 0,
				height INTEGER NOT NULL DEFAULT 0,
				content_type TEXT NOT NULL,
				bytes INTEGER NOT NULL,
				sha256 TEXT NOT NULL,
				storage_path TEXT NOT NULL,
				ui_state_json TEXT NOT NULL DEFAULT '',
				created_at INTEGER NOT NULL,
				updated_at INTEGER NOT NULL,
				PRIMARY KEY (thread_id, id)
			)`,
			`CREATE INDEX IF NOT EXISTS idx_remote_visuals_replica_id ON remote_visuals_replica(id)`,
		},
	},
	{
		Version: 20,
		Name:    "deleted_machines",
		Statements: []string{
			`CREATE TABLE IF NOT EXISTS deleted_machines (
				host_id TEXT PRIMARY KEY,
				name TEXT NOT NULL,
				provider_id TEXT NOT NULL DEFAULT '',
				sandbox_id TEXT NOT NULL DEFAULT '',
				deleted_at INTEGER NOT NULL
			)`,
		},
	},
	{
		Version: 21,
		Name:    "crew_on_other_machines",
		Statements: []string{
			// On the hub: crew that run on other machines, and what they report.
			`CREATE TABLE crew_links (
				thread_id TEXT PRIMARY KEY,
				host_id TEXT NOT NULL,
				captain_id TEXT NOT NULL,
				parent_thread_id TEXT NOT NULL DEFAULT '',
				title TEXT NOT NULL DEFAULT '',
				starting INTEGER NOT NULL DEFAULT 0,
				archived INTEGER NOT NULL DEFAULT 0,
				leaving INTEGER NOT NULL DEFAULT 0,
				created_at INTEGER NOT NULL
			)`,
			`CREATE INDEX idx_crew_links_captain ON crew_links(captain_id)`,
			`CREATE INDEX idx_crew_links_host ON crew_links(host_id)`,
			`CREATE TABLE crew_inbox (
				id TEXT PRIMARY KEY,
				thread_id TEXT NOT NULL,
				target_id TEXT NOT NULL,
				payload_json TEXT NOT NULL,
				created_at INTEGER NOT NULL,
				delivered_at INTEGER
			)`,
			`CREATE INDEX idx_crew_inbox_delivered ON crew_inbox(delivered_at)`,
			// On the crew's machine: who their Captain is, which has no row in
			// threads there, and reports that the hub hasn't stored yet.
			`CREATE TABLE crew_captains (
				thread_id TEXT PRIMARY KEY REFERENCES threads(id) ON DELETE CASCADE,
				captain_id TEXT NOT NULL,
				parent_thread_id TEXT NOT NULL DEFAULT '',
				title TEXT NOT NULL DEFAULT '',
				alias TEXT NOT NULL DEFAULT '',
				rules TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE INDEX idx_crew_captains_captain ON crew_captains(captain_id)`,
			`CREATE TABLE crew_outbox (
				id TEXT PRIMARY KEY,
				thread_id TEXT NOT NULL,
				target_id TEXT NOT NULL,
				payload_json TEXT NOT NULL,
				created_at INTEGER NOT NULL
			)`,
		},
	},
	{
		Version: 22,
		Name:    "captains_on_vms",
		Statements: []string{
			// On the hub: the Captains on its sandboxes that may have crew elsewhere.
			`CREATE TABLE remote_captains (
				captain_id TEXT PRIMARY KEY,
				host_id TEXT NOT NULL,
				permission_mode TEXT NOT NULL DEFAULT '',
				card_json TEXT NOT NULL DEFAULT '{}',
				asked_at INTEGER NOT NULL DEFAULT 0
			)`,
			`ALTER TABLE crew_links ADD COLUMN by_hub INTEGER NOT NULL DEFAULT 0`,
			// From now on, only what the user or a Captain on this record does puts
			// one here. Those that the hub had listed before are taken over once.
			`INSERT INTO remote_captains (captain_id, host_id, card_json)
				SELECT thread_id, host_id, json_object('thread', json_object('id', thread_id, 'kind', 'captain', 'title', title))
				FROM remote_threads_replica
				WHERE kind = 'captain' AND host_id IN (SELECT id FROM hosts WHERE kind = 'sandbox')
					AND thread_id NOT IN (SELECT thread_id FROM crew_links)`,
		},
	},
	{
		Version: 23,
		Name:    "waiting_messages",
		Statements: []string{
			// On the hub: messages for a sandbox that sleeps.
			`CREATE TABLE waiting_messages (
				seq INTEGER PRIMARY KEY AUTOINCREMENT,
				id TEXT NOT NULL UNIQUE,
				thread_id TEXT NOT NULL,
				host_id TEXT NOT NULL,
				params_json TEXT NOT NULL,
				shown_json TEXT NOT NULL,
				error TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE INDEX idx_waiting_messages_thread ON waiting_messages(thread_id)`,
		},
	},
	{
		Version: 24,
		Name:    "issues_from_vms",
		Statements: []string{
			// captain_id can only name a thread of this daemon.
			`ALTER TABLE issues ADD COLUMN remote_captain_id TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE issues ADD COLUMN from_host_id TEXT NOT NULL DEFAULT ''`,
			// The issues that the hub took over from its sandboxes, also those that
			// the user has deleted since.
			`CREATE TABLE issue_takeovers (
				issue_id TEXT PRIMARY KEY,
				host_id TEXT NOT NULL,
				taken_at INTEGER NOT NULL
			)`,
		},
	},
	{
		Version: 26,
		Name:    "issue_outbox",
		Statements: []string{
			// On a sandbox: changes to the hub's issues that it hasn't answered.
			`CREATE TABLE issue_outbox (
				seq INTEGER PRIMARY KEY AUTOINCREMENT,
				id TEXT NOT NULL UNIQUE,
				thread_id TEXT NOT NULL,
				call_json TEXT NOT NULL
			)`,
		},
	},
	{
		Version: 27,
		Name:    "queued_message_settings",
		Statements: []string{
			`ALTER TABLE queued_messages ADD COLUMN settings_json TEXT`,
		},
	},
	{
		Version: 28,
		Name:    "request_reasons",
		Statements: []string{
			`ALTER TABLE runtime_requests ADD COLUMN reason TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE runtime_requests ADD COLUMN once_only INTEGER NOT NULL DEFAULT 0`,
		},
	},
	{
		Version: 29,
		Name:    "waiting_message_sends",
		Statements: []string{
			`ALTER TABLE waiting_messages ADD COLUMN sends INTEGER NOT NULL DEFAULT 0`,
			`ALTER TABLE waiting_messages ADD COLUMN send_failed INTEGER NOT NULL DEFAULT 0`,
			// These were Go errors, which can hold IDs and tokens.
			`UPDATE waiting_messages SET error = CASE WHEN host_id IN (SELECT host_id FROM deleted_machines) THEN 'The machine was deleted or removed from Nova. This message was not sent.'
				ELSE 'The machine could not be reached. The message is sent when the machine is online again.' END
				WHERE error <> ''`,
		},
	},
	{
		Version: 30,
		Name:    "github_issue_sync",
		Statements: []string{
			// What the user agreed to for a project, and how far the sync got.
			`CREATE TABLE github_issue_sync (
				project_id TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
				enabled INTEGER NOT NULL,
				repo_id INTEGER NOT NULL,
				repo_name TEXT NOT NULL,
				agreed_private INTEGER NOT NULL,
				account TEXT NOT NULL,
				existing INTEGER NOT NULL,
				started_at INTEGER NOT NULL,
				progress_json TEXT NOT NULL DEFAULT '{}'
			)`,
			// Two projects would each copy the other's issues.
			`CREATE UNIQUE INDEX idx_github_issue_sync_repo ON github_issue_sync(repo_id) WHERE enabled = 1`,
			// These two outlive a deleted issue or comment, which would come back
			// from GitHub otherwise. number and github_id are 0 until GitHub has
			// answered; marker finds what was made without an answer.
			`CREATE TABLE github_issue_links (
				issue_id TEXT NOT NULL,
				repo_id INTEGER NOT NULL,
				number INTEGER NOT NULL DEFAULT 0,
				url TEXT NOT NULL DEFAULT '',
				author TEXT NOT NULL DEFAULT '',
				marker TEXT NOT NULL DEFAULT '',
				tried_at INTEGER NOT NULL DEFAULT 0,
				agreed_json TEXT NOT NULL DEFAULT '{}',
				gone INTEGER NOT NULL DEFAULT 0,
				comments_due INTEGER NOT NULL DEFAULT 0,
				problem TEXT NOT NULL DEFAULT '',
				PRIMARY KEY (issue_id, repo_id)
			)`,
			`CREATE UNIQUE INDEX idx_github_issue_links_number ON github_issue_links(repo_id, number) WHERE number > 0`,
			`CREATE TABLE github_comment_links (
				comment_id TEXT NOT NULL,
				issue_id TEXT NOT NULL,
				repo_id INTEGER NOT NULL,
				github_id INTEGER NOT NULL DEFAULT 0,
				url TEXT NOT NULL DEFAULT '',
				author TEXT NOT NULL DEFAULT '',
				marker TEXT NOT NULL DEFAULT '',
				tried_at INTEGER NOT NULL DEFAULT 0,
				agreed_body TEXT NOT NULL DEFAULT '',
				only_here INTEGER NOT NULL DEFAULT 0,
				problem TEXT NOT NULL DEFAULT '',
				PRIMARY KEY (comment_id, repo_id)
			)`,
			`CREATE UNIQUE INDEX idx_github_comment_links_github ON github_comment_links(repo_id, github_id) WHERE github_id > 0`,
			`CREATE INDEX idx_github_comment_links_issue ON github_comment_links(issue_id)`,
		},
	},
	{
		Version: 31,
		Name:    "request_raw_input",
		Statements: []string{
			`ALTER TABLE runtime_requests ADD COLUMN raw_input INTEGER NOT NULL DEFAULT 0`,
		},
	},
	{
		Version:    32,
		Name:       "deleted_machines_confirmed",
		Statements: []string{`ALTER TABLE deleted_machines ADD COLUMN confirmed INTEGER NOT NULL DEFAULT 0`},
	},
	{
		Version: 33,
		Name:    "access_before_plan",
		Statements: []string{
			`ALTER TABLE threads ADD COLUMN access_before_plan TEXT NOT NULL DEFAULT ''`,
		},
	},
	{
		Version: projectCopiesVersion,
		Name:    "project_copies",
		Statements: []string{
			`CREATE TABLE IF NOT EXISTS project_copies (
				host_id TEXT NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
				copy_id TEXT NOT NULL,
				project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
				root_path TEXT NOT NULL DEFAULT '',
				created_at INTEGER NOT NULL,
				PRIMARY KEY (host_id, copy_id),
				UNIQUE (host_id, project_id)
			)`,
			`CREATE INDEX IF NOT EXISTS idx_project_copies_project ON project_copies(project_id)`,
		},
	},
	{
		Version: 35,
		Name:    "turn_items_page_indexes",
		Statements: []string{
			`CREATE INDEX IF NOT EXISTS idx_turn_items_thread_message ON turn_items(thread_id, message_id)`,
			`CREATE INDEX IF NOT EXISTS idx_turn_items_thread_created ON turn_items(thread_id, created_at ASC, ordinal ASC)`,
			`ALTER TABLE remote_threads_replica ADD COLUMN active_run_id TEXT NOT NULL DEFAULT ''`,
		},
	},
	{
		Version:    36,
		Name:       "crew_links_replaces",
		Statements: []string{`ALTER TABLE crew_links ADD COLUMN replaces TEXT NOT NULL DEFAULT ''`},
	},
	{
		Version: 37,
		Name:    "push_notifications",
		Statements: []string{
			`CREATE TABLE IF NOT EXISTS push_devices (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL DEFAULT '',
				system TEXT NOT NULL,
				token TEXT NOT NULL,
				hub_ref TEXT NOT NULL DEFAULT '',
				remote_token_id TEXT REFERENCES remote_tokens(id) ON DELETE CASCADE,
				problem TEXT NOT NULL DEFAULT '',
				created_at INTEGER NOT NULL,
				seen_at INTEGER NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS push_outbox (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				phone_id TEXT NOT NULL REFERENCES push_devices(id) ON DELETE CASCADE,
				event_key TEXT NOT NULL,
				host_id TEXT NOT NULL DEFAULT '',
				thread_id TEXT NOT NULL,
				request_id TEXT NOT NULL DEFAULT '',
				run_status TEXT NOT NULL DEFAULT '',
				happened_at INTEGER NOT NULL,
				attempts INTEGER NOT NULL DEFAULT 0,
				next_at INTEGER NOT NULL,
				done_at INTEGER,
				UNIQUE (event_key, phone_id)
			)`,
			`CREATE INDEX IF NOT EXISTS idx_push_outbox_open ON push_outbox(next_at) WHERE done_at IS NULL`,
		},
	},
	{
		Version: 38,
		Name:    "run_starters",
		Statements: []string{
			`ALTER TABLE runs ADD COLUMN started_by TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE runs ADD COLUMN answer TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE queued_messages ADD COLUMN started_by TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE push_outbox ADD COLUMN started_by TEXT NOT NULL DEFAULT ''`,
		},
	},
	{
		Version: 39,
		Name:    "thread_reads",
		Statements: []string{
			`ALTER TABLE threads ADD COLUMN answered_at INTEGER`,
			// Not tied to threads: the hub also has the marks of threads elsewhere.
			`CREATE TABLE thread_reads (
				thread_id TEXT PRIMARY KEY,
				read_answer_at INTEGER NOT NULL DEFAULT 0,
				marked_unread INTEGER NOT NULL DEFAULT 0
			)`,
			`INSERT INTO thread_reads (thread_id, marked_unread) SELECT id, 1 FROM threads WHERE unread_count > 0`,
		},
	},
	{
		Version:    40,
		Name:       "runtime_request_files",
		Statements: []string{`ALTER TABLE runtime_requests ADD COLUMN files_json TEXT`},
	},
	{
		Version: 41,
		Name:    "run_continues",
		Statements: []string{
			`ALTER TABLE runs ADD COLUMN continues TEXT NOT NULL DEFAULT ''`,
			// Those of before don't all go on now.
			`UPDATE runs SET continues = 'earlier' WHERE status = 'aborted' AND error = 'daemon restarted before run completed'`,
		},
	},
	{
		Version:    42,
		Name:       "instructions_told",
		Statements: []string{`ALTER TABLE runs ADD COLUMN instructions_told TEXT`},
	},
	{
		Version: 43,
		Name:    "run_limits",
		Statements: []string{
			`ALTER TABLE runs ADD COLUMN limit_login TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE runs ADD COLUMN limit_resets_at INTEGER`,
			`ALTER TABLE runs ADD COLUMN limit_choice TEXT NOT NULL DEFAULT ''`,
			`CREATE INDEX idx_runs_limit ON runs(limit_resets_at) WHERE limit_login <> ''`,
		},
	},
	{
		Version:    44,
		Name:       "tool_input",
		Statements: []string{`ALTER TABLE turn_items ADD COLUMN input_json TEXT NOT NULL DEFAULT ''`},
	},
	{
		Version: 45,
		Name:    "turn_order",
		Statements: []string{
			`ALTER TABLE messages ADD COLUMN thoughts_json TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE turn_items ADD COLUMN text_at INTEGER`, // none: not noted
			`ALTER TABLE turn_items ADD COLUMN thought_at INTEGER`,
			`ALTER TABLE turn_items ADD COLUMN parent_item_id TEXT NOT NULL DEFAULT ''`,
		},
	},
	{
		Version: 46,
		Name:    "queued_message_edit",
		Statements: []string{
			`ALTER TABLE queued_messages ADD COLUMN edit_id TEXT NOT NULL DEFAULT ''`,
			`ALTER TABLE queued_messages ADD COLUMN edit_due INTEGER NOT NULL DEFAULT 0`,
		},
	},
	{
		Version: 47,
		Name:    "access_choices",
		Statements: []string{
			// On the hub: what the user last chose for a thread on another machine.
			`CREATE TABLE access_choices (
				thread_id TEXT PRIMARY KEY,
				permission_mode TEXT NOT NULL DEFAULT '',
				chosen_at INTEGER NOT NULL,
				done INTEGER NOT NULL DEFAULT 0
			)`,
		},
	},
}

func (s *Store) migrate(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if _, err := s.writer.Execute(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		name TEXT NOT NULL,
		applied_at INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	rows, err := s.writer.Query(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return fmt.Errorf("read schema_migrations: %w", err)
	}
	applied := make(map[int]bool, len(rows.Values))
	for _, row := range rows.Values {
		if len(row) > 0 {
			applied[asInt(row[0])] = true
		}
	}

	ordered := make([]Migration, len(schemaMigrations))
	copy(ordered, schemaMigrations)
	sort.Slice(ordered, func(i, j int) bool {
		return ordered[i].Version < ordered[j].Version
	})

	for _, m := range ordered {
		if applied[m.Version] {
			continue
		}
		if m.DisableForeignKeys {
			if _, err := s.writer.Execute(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
				return fmt.Errorf("disable foreign_keys for migration %d (%s): %w", m.Version, m.Name, err)
			}
		}
		stmts := make([]sqlite.Statement, 0, len(m.Statements)+1)
		for _, sqlText := range m.Statements {
			stmts = append(stmts, sqlite.Statement{SQL: sqlText})
		}
		stmts = append(stmts, sqlite.Statement{
			SQL:  "INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)",
			Args: []any{m.Version, m.Name, timeToInt64(nowUTC())},
		})
		_, txErr := s.writer.Transaction(ctx, stmts)
		if m.DisableForeignKeys {
			_, _ = s.writer.Execute(ctx, "PRAGMA foreign_keys = ON")
		}
		if txErr != nil {
			return fmt.Errorf("apply migration %d (%s): %w", m.Version, m.Name, txErr)
		}
	}
	return nil
}

// SchemaVersion returns the highest applied migration version.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	rows, err := s.readQuery(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations")
	if err != nil {
		return 0, err
	}
	if len(rows.Values) == 0 || len(rows.Values[0]) == 0 {
		return 0, nil
	}
	return asInt(rows.Values[0][0]), nil
}

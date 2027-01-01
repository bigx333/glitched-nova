package store

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

// ErrPairingCodeExpired is returned when attempting to redeem an expired pairing code.
var ErrPairingCodeExpired = errors.New("store: pairing code expired")

// ErrPairingCodeRedeemed is returned when attempting to redeem an already-used pairing code.
var ErrPairingCodeRedeemed = errors.New("store: pairing code already redeemed")

// RemoteTokenRecord describes a hashed remote client bearer token stored in SQLite.
// The raw token secret is never persisted or returned.
type RemoteTokenRecord struct {
	ID         string         `json:"id"`
	Label      string         `json:"label"`
	Scope      protocol.Scope `json:"scope"`
	CreatedAt  time.Time      `json:"createdAt"`
	LastUsedAt *time.Time     `json:"lastUsedAt,omitempty"`
	RevokedAt  *time.Time     `json:"revokedAt,omitempty"`
}

const hostSelectCols = `
	id, name, kind, transport, status, is_local, address, http_url, ws_url,
	tls_required, token_header, extra_headers_json, ssh_json, ` + ownSandboxProjects + `,
	enabled, has_token, platform, arch, hostname, version, build_id,
	protocol_version, capabilities_json, latency_ms, active_runs, active_terminals,
	last_error, last_seen_at, created_at, updated_at`

// --- Hosts ---

// UpsertHost inserts or updates a Host record in SQLite and returns the persisted Host.
func (s *Store) UpsertHost(ctx context.Context, h protocol.Host) (protocol.Host, error) {
	return s.saveHost(ctx, h, nil)
}

// UpdateHost changes a host. It returns ErrNotFound if it was removed.
func (s *Store) UpdateHost(ctx context.Context, h protocol.Host) (protocol.Host, error) {
	return s.saveHost(ctx, h, hasRow(ctx, `SELECT 1 FROM hosts WHERE id = ?`, strings.TrimSpace(h.ID)))
}

// ChangeHost changes the record of a host as it is now. Nothing else is written
// in between. It returns ErrNotFound if the host was removed, and writes nothing
// if change fails. What change wrote elsewhere, its undo takes back if the record
// can't be written.
func (s *Store) ChangeHost(ctx context.Context, id string, change func(*protocol.Host) (undo func() error, err error)) (protocol.Host, error) {
	err := s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		rows, err := w.Query(ctx, `SELECT `+hostSelectCols+` FROM hosts WHERE id = ?`, strings.TrimSpace(id))
		if err == nil && len(rows.Values) == 0 {
			err = ErrNotFound
		}
		if err != nil {
			return err
		}
		h := scanHost(rows.Values[0])
		undo, err := change(&h)
		if err != nil {
			return err
		}
		stmt, err := hostStatement(&h)
		if err == nil {
			_, err = w.Transaction(ctx, []sqlite.Statement{stmt})
		}
		if err != nil && undo != nil {
			err = errors.Join(err, undo())
		}
		return err
	})
	if err != nil {
		return protocol.Host{}, err
	}
	return s.GetHost(ctx, id)
}

// SaveSandboxHost makes or changes the host of a sandbox. It returns ErrNotFound
// if the sandbox itself has no record any more, or was deleted by its provider.
func (s *Store) SaveSandboxHost(ctx context.Context, h protocol.Host, sandboxID string) (protocol.Host, error) {
	return s.saveHost(ctx, h, hasRow(ctx, `SELECT 1 FROM sandbox_instances
		WHERE id = ? AND ? NOT IN (SELECT host_id FROM deleted_machines)`, strings.TrimSpace(sandboxID), h.ID))
}

func hasRow(ctx context.Context, query string, args ...any) func(*sqlite.DB) error {
	return func(w *sqlite.DB) error {
		rows, err := w.Query(ctx, query, args...)
		if err == nil && len(rows.Values) == 0 {
			err = ErrNotFound
		}
		return err
	}
}

// writeIf runs stmts if check, which may be nil, allows it. Nothing else is
// written in between.
func (s *Store) writeIf(ctx context.Context, check func(*sqlite.DB) error, stmts ...sqlite.Statement) error {
	return s.lockedIf(ctx, check, func(w *sqlite.DB) error {
		_, err := w.Transaction(ctx, stmts)
		return err
	})
}

func (s *Store) lockedIf(ctx context.Context, check, fn func(*sqlite.DB) error) error {
	return s.WithWriteLock(ctx, func(w *sqlite.DB) error {
		if check != nil {
			if err := check(w); err != nil {
				return err
			}
		}
		return fn(w)
	})
}

func (s *Store) saveHost(ctx context.Context, h protocol.Host, check func(*sqlite.DB) error) (protocol.Host, error) {
	stmt, err := hostStatement(&h)
	if err == nil {
		err = s.writeIf(ctx, check, stmt)
	}
	if err != nil {
		return protocol.Host{}, err
	}
	return s.GetHost(ctx, h.ID)
}

// hostStatement completes a host and returns what saves it.
func hostStatement(h *protocol.Host) (sqlite.Statement, error) {
	h.ID = strings.TrimSpace(h.ID)
	h.Name = strings.TrimSpace(h.Name)
	if h.ID == "" {
		h.ID = "host_" + uuid.NewString()
	}
	if h.Name == "" {
		return sqlite.Statement{}, fmt.Errorf("%w: host name is required", ErrInvalidInput)
	}
	if h.Kind == "" {
		if h.IsLocal {
			h.Kind = protocol.HostKindLocal
		} else if h.Sandbox != nil {
			h.Kind = protocol.HostKindSandbox
		} else {
			h.Kind = protocol.HostKindMachine
		}
	}
	if h.Transport == "" {
		if h.IsLocal {
			h.Transport = protocol.HostTransportLocal
		} else if h.Sandbox != nil {
			h.Transport = protocol.HostTransportSandbox
		} else {
			h.Transport = protocol.HostTransportDirect
		}
	}
	if h.Status == "" {
		h.Status = protocol.HostStatusOffline
	}

	now := nowUTC()
	if h.CreatedAt.IsZero() {
		h.CreatedAt = now
	}
	h.UpdatedAt = now

	extraHeadersJSON, err := marshalOptionalJSON(h.ExtraHeaders)
	if err != nil {
		return sqlite.Statement{}, fmt.Errorf("marshal host extraHeaders: %w", err)
	}
	sshJSON, err := marshalOptionalJSON(h.SSH)
	if err != nil {
		return sqlite.Statement{}, fmt.Errorf("marshal host ssh config: %w", err)
	}
	sandbox := h.Sandbox
	if sandbox != nil {
		kept := *sandbox
		kept.CachedThreads = slices.Clone(kept.CachedThreads)
		for i, th := range kept.CachedThreads {
			kept.CachedThreads[i] = th.ToStore()
		}
		sandbox = &kept
	}
	sandboxJSON, err := marshalOptionalJSON(sandbox)
	if err != nil {
		return sqlite.Statement{}, fmt.Errorf("marshal host sandbox meta: %w", err)
	}
	capsJSON, err := marshalOptionalJSON(h.Capabilities)
	if err != nil {
		return sqlite.Statement{}, fmt.Errorf("marshal host capabilities: %w", err)
	}

	return sqlite.Statement{
		SQL: `INSERT INTO hosts (
			id, name, kind, transport, status, is_local, address, http_url, ws_url,
			tls_required, token_header, extra_headers_json, ssh_json, sandbox_json,
			enabled, has_token, platform, arch, hostname, version, build_id,
			protocol_version, capabilities_json, latency_ms, active_runs, active_terminals,
			last_error, last_seen_at, created_at, updated_at
		) VALUES (
			?, ?, ?, ?, ?, ?, ?, ?, ?,
			?, ?, ?, ?, ?,
			?, ?, ?, ?, ?, ?, ?,
			?, ?, ?, ?, ?,
			?, ?, ?, ?
		) ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			kind = excluded.kind,
			transport = excluded.transport,
			status = excluded.status,
			is_local = excluded.is_local,
			address = excluded.address,
			http_url = excluded.http_url,
			ws_url = excluded.ws_url,
			tls_required = excluded.tls_required,
			token_header = excluded.token_header,
			extra_headers_json = excluded.extra_headers_json,
			ssh_json = excluded.ssh_json,
			sandbox_json = excluded.sandbox_json,
			enabled = excluded.enabled,
			has_token = excluded.has_token,
			platform = excluded.platform,
			arch = excluded.arch,
			hostname = excluded.hostname,
			version = excluded.version,
			build_id = excluded.build_id,
			protocol_version = excluded.protocol_version,
			capabilities_json = excluded.capabilities_json,
			latency_ms = excluded.latency_ms,
			active_runs = excluded.active_runs,
			active_terminals = excluded.active_terminals,
			last_error = excluded.last_error,
			last_seen_at = excluded.last_seen_at,
			updated_at = excluded.updated_at`,
		Args: []any{
			h.ID, h.Name, string(h.Kind), string(h.Transport), string(h.Status), boolToInt(h.IsLocal),
			h.Address, h.HTTPURL, h.WSURL,
			boolToInt(h.TLSRequired), h.TokenHeader, extraHeadersJSON, sshJSON, sandboxJSON,
			boolToInt(h.Enabled), boolToInt(h.HasToken), h.Platform, h.Arch, h.Hostname, h.Version, h.BuildID,
			h.ProtocolVersion, capsJSON, h.LatencyMs, h.ActiveRuns, h.ActiveTerminals,
			h.LastError, nullTime(h.LastSeenAt), timeToInt64(h.CreatedAt), timeToInt64(h.UpdatedAt),
		},
	}, nil
}

// GetHost fetches a single Host by ID.
func (s *Store) GetHost(ctx context.Context, id string) (protocol.Host, error) {
	rows, err := s.readQuery(ctx, `SELECT `+hostSelectCols+` FROM hosts WHERE id = ?`, strings.TrimSpace(id))
	if err != nil {
		return protocol.Host{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.Host{}, ErrNotFound
	}
	return scanHost(rows.Values[0]), nil
}

// ListHosts lists hosts ordered with local host first, then by name.
func (s *Store) ListHosts(ctx context.Context, includeDisabled bool) ([]protocol.Host, error) {
	query := `SELECT ` + hostSelectCols + ` FROM hosts`
	if !includeDisabled {
		query += ` WHERE enabled = 1`
	}
	query += ` ORDER BY is_local DESC, name ASC, id ASC`

	rows, err := s.readQuery(ctx, query)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.Host, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanHost(r))
	}
	return out, nil
}

// RestoreSandboxManagement fills only records written before managed was saved.
// Threads are evidence on those old records. A new hub can also have copies of
// chats from a delete preview, so never reconsider a stored false.
func (s *Store) RestoreSandboxManagement(ctx context.Context, label string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `UPDATE hosts SET sandbox_json = json_set(sandbox_json, '$.managed', json(CASE WHEN
			json_extract(sandbox_json, '$.ephemeral') OR json_extract(sandbox_json, '$.autoStopIdleExplicit')
			OR json_extract(sandbox_json, '$.forkedFrom') <> ''
			OR json_array_length(sandbox_json, '$.cachedThreads') > 0
			OR EXISTS (SELECT 1 FROM remote_threads_replica WHERE host_id = hosts.id)
			OR EXISTS (SELECT 1 FROM sandbox_instances sb WHERE sb.host_id = hosts.id
				AND sb.id = json_extract(sandbox_json, '$.sandboxId')
				AND sb.provider_id = json_extract(sandbox_json, '$.providerId')
				AND json_valid(sb.labels_json) AND json_extract(sb.labels_json, ?) = 'true')
			THEN 'true' ELSE 'false' END))
			WHERE kind = 'sandbox' AND json_valid(sandbox_json) AND json_type(sandbox_json, '$.managed') IS NULL`,
		Args: []any{`$."` + label + `"`},
	}})
	return err
}

// ManageSandbox records first use without moving the idle deadline or
// overwriting a concurrent change to the machine's address or state.
func (s *Store) ManageSandbox(ctx context.Context, hostID string) error {
	_, err := s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `UPDATE hosts SET sandbox_json = json_set(sandbox_json, '$.managed', json('true'))
			WHERE id = ? AND kind = 'sandbox' AND json_valid(sandbox_json)
			AND json_extract(sandbox_json, '$.managed') IS NOT 1`,
		Args: []any{hostID},
	}})
	return err
}

// SetSandboxProjects keeps the projects of a sandbox, and leaves the rest of its
// record alone.
func (s *Store) SetSandboxProjects(ctx context.Context, hostID string, projects []protocol.Project) error {
	raw, err := json.Marshal(projects)
	if err != nil {
		return err
	}
	_, err = s.WriteTx(ctx, []sqlite.Statement{{
		SQL: `UPDATE hosts SET sandbox_json = json_set(sandbox_json, '$.cachedProjects', json(?1))
			WHERE id = ?2 AND json_valid(sandbox_json) AND json_extract(sandbox_json, '$.cachedProjects') IS NOT json(?1)`,
		Args: []any{string(raw), hostID},
	}})
	return err
}

// DeleteHost permanently removes a host, and the records of sandboxes that name
// it. One that stayed would vouch for the next host with this ID.
func (s *Store) DeleteHost(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	return s.lockedIf(ctx, hasRow(ctx, `SELECT 1 FROM hosts WHERE id = ?`, id), func(w *sqlite.DB) error {
		// A host that was added by hand can be all there is of its sandbox. Work
		// that began before must not bring that one back either.
		sandboxes, err := w.Query(ctx, `SELECT provider_id, id FROM sandbox_instances WHERE host_id = ?1
			UNION SELECT json_extract(sandbox_json, '$.providerId'), trim(json_extract(sandbox_json, '$.sandboxId'))
			FROM hosts WHERE id = ?1 AND json_valid(sandbox_json)`, id)
		if err != nil {
			return err
		}
		if _, err := w.Transaction(ctx, []sqlite.Statement{
			{SQL: `DELETE FROM hosts WHERE id = ?`, Args: []any{id}},
			{SQL: `DELETE FROM sandbox_instances WHERE host_id = ?`, Args: []any{id}},
		}); err != nil {
			return err
		}
		for _, r := range sandboxes.Values {
			s.removedSandboxes[[3]string{asString(r[0]), asString(r[1]), id}] = s.sandboxRemovals.Add(1)
		}
		return nil
	})
}

// UpdateHostStatus updates connectivity status, last error, latency, and optional last_seen_at for a host.
func (s *Store) UpdateHostStatus(ctx context.Context, id string, status protocol.HostStatus, lastError string, latencyMs int64, seenAt *time.Time) error {
	nowNS := timeToInt64(nowUTC())
	var stmt sqlite.Statement
	if seenAt != nil && !seenAt.IsZero() {
		stmt = sqlite.Statement{
			SQL: `UPDATE hosts
			      SET status = ?, last_error = ?, latency_ms = ?, last_seen_at = ?, updated_at = ?
			      WHERE id = ?`,
			Args: []any{string(status), lastError, latencyMs, timeToInt64(*seenAt), nowNS, strings.TrimSpace(id)},
		}
	} else {
		stmt = sqlite.Statement{
			SQL: `UPDATE hosts
			      SET status = ?, last_error = ?, latency_ms = ?, updated_at = ?
			      WHERE id = ?`,
			Args: []any{string(status), lastError, latencyMs, nowNS, strings.TrimSpace(id)},
		}
	}
	results, err := s.WriteTx(ctx, []sqlite.Statement{stmt})
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

func scanHost(r []any) protocol.Host {
	h := protocol.Host{
		ID:              asString(r[0]),
		Name:            asString(r[1]),
		Kind:            protocol.HostKind(asString(r[2])),
		Transport:       protocol.HostTransport(asString(r[3])),
		Status:          protocol.HostStatus(asString(r[4])),
		IsLocal:         asBool(r[5]),
		Address:         asString(r[6]),
		HTTPURL:         asString(r[7]),
		WSURL:           asString(r[8]),
		TLSRequired:     asBool(r[9]),
		TokenHeader:     asString(r[10]),
		Enabled:         asBool(r[14]),
		HasToken:        asBool(r[15]),
		Platform:        asString(r[16]),
		Arch:            asString(r[17]),
		Hostname:        asString(r[18]),
		Version:         asString(r[19]),
		BuildID:         asString(r[20]),
		ProtocolVersion: asInt(r[21]),
		LatencyMs:       asInt64(r[23]),
		ActiveRuns:      asInt(r[24]),
		ActiveTerminals: asInt(r[25]),
		LastError:       asString(r[26]),
		LastSeenAt:      asTimePtr(r[27]),
		CreatedAt:       asTime(r[28]),
		UpdatedAt:       asTime(r[29]),
	}
	if s := asString(r[11]); s != "" {
		_ = unmarshalJSONString(s, &h.ExtraHeaders)
	}
	if s := asString(r[12]); s != "" {
		var sshCfg protocol.HostSSHConfig
		if unmarshalJSONString(s, &sshCfg) == nil {
			h.SSH = &sshCfg
		}
	}
	if s := asString(r[13]); s != "" {
		var sbMeta protocol.HostSandboxMeta
		if unmarshalJSONString(s, &sbMeta) == nil {
			h.Sandbox = &sbMeta
		}
	}
	if s := asString(r[22]); s != "" {
		_ = unmarshalJSONString(s, &h.Capabilities)
	}
	return h
}

// --- Remote Tokens ---

func hashRemoteToken(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return hex.EncodeToString(sum[:])
}

// CreateRemoteToken stores a SHA-256 hashed remote client token and returns its metadata record.
func (s *Store) CreateRemoteToken(ctx context.Context, label, rawToken string, scope protocol.Scope) (RemoteTokenRecord, error) {
	label = strings.TrimSpace(label)
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return RemoteTokenRecord{}, fmt.Errorf("%w: remote token is required", ErrInvalidInput)
	}
	if label == "" {
		label = "remote-client"
	}
	if scope == "" {
		scope = protocol.ScopeFull
	}

	now := nowUTC()
	rec := RemoteTokenRecord{
		ID:        "rtok_" + uuid.NewString(),
		Label:     label,
		Scope:     scope,
		CreatedAt: now,
	}
	tokenHash := hashRemoteToken(rawToken)

	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO remote_tokens (id, label, token_hash, scope, created_at, last_used_at, revoked_at)
			      VALUES (?, ?, ?, ?, ?, NULL, NULL)`,
			Args: []any{rec.ID, rec.Label, tokenHash, string(rec.Scope), timeToInt64(now)},
		},
	})
	if err != nil {
		return RemoteTokenRecord{}, err
	}
	return rec, nil
}

// ValidateRemoteToken checks rawToken against stored non-revoked token hashes in
// constant time. On match it updates last_used_at and returns (record, true, nil).
func (s *Store) ValidateRemoteToken(ctx context.Context, rawToken string) (RemoteTokenRecord, bool, error) {
	return s.validateRemoteToken(ctx, rawToken, true)
}

// CheckRemoteToken authenticates a connection to a closed sandbox without
// writing to its database.
func (s *Store) CheckRemoteToken(ctx context.Context, rawToken string) (RemoteTokenRecord, bool, error) {
	return s.validateRemoteToken(ctx, rawToken, false)
}

func (s *Store) validateRemoteToken(ctx context.Context, rawToken string, recordUse bool) (RemoteTokenRecord, bool, error) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return RemoteTokenRecord{}, false, nil
	}
	candidateHash := hashRemoteToken(rawToken)

	var matched RemoteTokenRecord
	var ok bool
	now := nowUTC()
	nowNS := timeToInt64(now)

	access := s.WithWriteLock
	if !recordUse {
		access = s.withReader
	}
	err := access(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT id, label, token_hash, scope, created_at, last_used_at, revoked_at
			FROM remote_tokens WHERE token_hash = ? AND revoked_at IS NULL`, candidateHash)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return nil
		}
		r := rows.Values[0]
		storedHash := asString(r[2])
		if subtle.ConstantTimeCompare([]byte(candidateHash), []byte(storedHash)) != 1 {
			return nil
		}
		rec := RemoteTokenRecord{
			ID:         asString(r[0]),
			Label:      asString(r[1]),
			Scope:      protocol.Scope(asString(r[3])),
			CreatedAt:  asTime(r[4]),
			LastUsedAt: &now,
			RevokedAt:  asTimePtr(r[6]),
		}
		if !recordUse {
			rec.LastUsedAt = asTimePtr(r[5])
			matched, ok = rec, true
			return nil
		}
		if _, err := writer.Transaction(ctx, []sqlite.Statement{
			{
				SQL:  `UPDATE remote_tokens SET last_used_at = ? WHERE id = ?`,
				Args: []any{nowNS, rec.ID},
			},
		}); err != nil {
			return err
		}
		matched = rec
		ok = true
		return nil
	})
	if err != nil {
		return RemoteTokenRecord{}, false, err
	}
	return matched, ok, nil
}

// RevokeRemoteToken marks a remote token as revoked so future authentications
// fail immediately. A phone that was paired with it gets no more notifications.
func (s *Store) RevokeRemoteToken(ctx context.Context, id string) error {
	results, err := s.WriteTx(ctx, revokeRemoteToken(strings.TrimSpace(id)))
	if err != nil {
		return err
	}
	if len(results) == 0 || results[0].Changes == 0 {
		return ErrNotFound
	}
	return nil
}

func revokeRemoteToken(id string) []sqlite.Statement {
	return []sqlite.Statement{
		{SQL: `UPDATE remote_tokens SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ?`, Args: []any{timeToInt64(nowUTC()), id}},
		{SQL: `DELETE FROM push_devices WHERE remote_token_id = ?`, Args: []any{id}},
	}
}

// RemoteTokenHolds reports whether a remote token wasn't revoked.
func (s *Store) RemoteTokenHolds(ctx context.Context, id string) (bool, error) {
	rows, err := s.readQuery(ctx, `SELECT 1 FROM remote_tokens WHERE id = ? AND revoked_at IS NULL`, id)
	return len(rows.Values) > 0, err
}

// RemoteTokenHashes returns the hashes of all tokens that weren't revoked.
func (s *Store) RemoteTokenHashes(ctx context.Context) ([]string, error) {
	rows, err := s.readQuery(ctx, `SELECT token_hash FROM remote_tokens WHERE revoked_at IS NULL`)
	hashes := make([]string, 0, len(rows.Values))
	for _, r := range rows.Values {
		hashes = append(hashes, asString(r[0]))
	}
	return hashes, err
}

// ListRemoteTokens lists stored remote client token records (never raw secrets).
func (s *Store) ListRemoteTokens(ctx context.Context, includeRevoked bool) ([]RemoteTokenRecord, error) {
	query := `SELECT id, label, scope, created_at, last_used_at, revoked_at FROM remote_tokens`
	if !includeRevoked {
		query += ` WHERE revoked_at IS NULL`
	}
	query += ` ORDER BY created_at DESC`

	rows, err := s.readQuery(ctx, query)
	if err != nil {
		return nil, err
	}
	out := make([]RemoteTokenRecord, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, RemoteTokenRecord{
			ID:         asString(r[0]),
			Label:      asString(r[1]),
			Scope:      protocol.Scope(asString(r[2])),
			CreatedAt:  asTime(r[3]),
			LastUsedAt: asTimePtr(r[4]),
			RevokedAt:  asTimePtr(r[5]),
		})
	}
	return out, nil
}

// --- Pairing Codes ---

func hashPairingCode(norm string) string {
	sum := sha256.Sum256([]byte(norm))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// CreatePairingCode persists a short-lived single-use pairing code.
func (s *Store) CreatePairingCode(ctx context.Context, pc protocol.HostPairCode) (protocol.HostPairCode, error) {
	pc.Code = strings.ToUpper(strings.TrimSpace(pc.Code))
	if pc.Code == "" {
		return protocol.HostPairCode{}, fmt.Errorf("%w: pairing code is required", ErrInvalidInput)
	}
	now := nowUTC()
	if pc.CreatedAt.IsZero() {
		pc.CreatedAt = now
	}
	if pc.ExpiresAt.IsZero() {
		pc.ExpiresAt = pc.CreatedAt.Add(10 * time.Minute)
	}

	_, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL: `INSERT INTO pairing_codes (code, host_id, label, http_url, ws_url, expires_at, redeemed_at, created_at)
			      VALUES (?, ?, ?, ?, ?, ?, NULL, ?)`,
			Args: []any{
				hashPairingCode(pc.Code), pc.HostID, pc.Label, pc.HTTPURL, pc.WSURL,
				timeToInt64(pc.ExpiresAt), timeToInt64(pc.CreatedAt),
			},
		},
	})
	if err != nil {
		return protocol.HostPairCode{}, err
	}
	pc.RedeemedAt = nil
	return pc, nil
}

// RedeemPairingCode atomically validates and consumes a single-use pairing code.
// Returns ErrNotFound if missing, ErrPairingCodeRedeemed if already used, or
// ErrPairingCodeExpired if past ExpiresAt.
func (s *Store) RedeemPairingCode(ctx context.Context, code string) (protocol.HostPairCode, error) {
	norm := strings.ToUpper(strings.TrimSpace(code))
	if norm == "" {
		return protocol.HostPairCode{}, fmt.Errorf("%w: pairing code is required", ErrInvalidInput)
	}

	hashed := hashPairingCode(norm)
	now := nowUTC()
	nowNS := timeToInt64(now)
	var out protocol.HostPairCode

	err := s.WithWriteLock(ctx, func(writer *sqlite.DB) error {
		rows, err := writer.Query(ctx, `SELECT code, host_id, label, http_url, ws_url, expires_at, redeemed_at, created_at
			FROM pairing_codes WHERE code = ? OR code = ?`, hashed, norm)
		if err != nil {
			return err
		}
		if len(rows.Values) == 0 {
			return ErrNotFound
		}
		r := rows.Values[0]
		storedCode := asString(r[0])
		pc := protocol.HostPairCode{
			Code:       norm,
			HostID:     asString(r[1]),
			Label:      asString(r[2]),
			HTTPURL:    asString(r[3]),
			WSURL:      asString(r[4]),
			ExpiresAt:  asTime(r[5]),
			RedeemedAt: asTimePtr(r[6]),
			CreatedAt:  asTime(r[7]),
		}
		if pc.RedeemedAt != nil {
			return ErrPairingCodeRedeemed
		}
		if !pc.ExpiresAt.IsZero() && now.After(pc.ExpiresAt) {
			return ErrPairingCodeExpired
		}

		res, err := writer.Transaction(ctx, []sqlite.Statement{
			{
				SQL:  `UPDATE pairing_codes SET redeemed_at = ? WHERE code = ? AND redeemed_at IS NULL`,
				Args: []any{nowNS, storedCode},
			},
		})
		if err != nil {
			return err
		}
		if len(res) == 0 || res[0].Changes == 0 {
			return ErrPairingCodeRedeemed
		}
		pc.RedeemedAt = &now
		out = pc
		return nil
	})
	if err != nil {
		return protocol.HostPairCode{}, err
	}
	return out, nil
}

// ActivePairingStatus reports whether any unredeemed, unexpired pairing code is
// currently active at now, along with the latest active expiry timestamp.
func (s *Store) ActivePairingStatus(ctx context.Context, now time.Time) (bool, *time.Time, error) {
	if now.IsZero() {
		now = nowUTC()
	}
	rows, err := s.readQuery(ctx,
		`SELECT MAX(expires_at) FROM pairing_codes WHERE redeemed_at IS NULL AND expires_at > ?`,
		timeToInt64(now.UTC()),
	)
	if err != nil {
		return false, nil, err
	}
	if len(rows.Values) == 0 || len(rows.Values[0]) == 0 {
		return false, nil, nil
	}
	exp := asTimePtr(rows.Values[0][0])
	if exp == nil || exp.IsZero() {
		return false, nil, nil
	}
	return true, exp, nil
}

// RevokeActivePairingCodes marks all unredeemed, unexpired pairing codes as
// redeemed/revoked at now so a daemon can exit pairing mode early.
func (s *Store) RevokeActivePairingCodes(ctx context.Context, now time.Time) (int64, error) {
	if now.IsZero() {
		now = nowUTC()
	}
	nowNS := timeToInt64(now.UTC())
	results, err := s.WriteTx(ctx, []sqlite.Statement{
		{
			SQL:  `UPDATE pairing_codes SET redeemed_at = ? WHERE redeemed_at IS NULL AND expires_at > ?`,
			Args: []any{nowNS, nowNS},
		},
	})
	if err != nil {
		return 0, err
	}
	if len(results) == 0 {
		return 0, nil
	}
	return int64(results[0].Changes), nil
}

// --- Sandbox Instances ---

const sandboxSelectCols = `
	id, provider_id, host_id, name, state, size, image, snapshot_id,
	platform, arch, work_dir, desktop_url, http_url, ws_url,
	labels_json, provider_meta_json, last_error, created_at, updated_at`

// DeleteFailedPrefix starts the LastError of a sandbox that its provider failed
// to delete.
const DeleteFailedPrefix = "Could not delete this sandbox: "

// UpsertSandbox inserts or updates a SandboxInstance record, also one that was
// removed. What runs beside a delete uses AddSandbox or UpdateSandbox.
func (s *Store) UpsertSandbox(ctx context.Context, sb protocol.SandboxInstance) (protocol.SandboxInstance, error) {
	return s.saveSandbox(ctx, sb, nil)
}

// hostOfSandbox matches the host ?2 if it is one of the sandbox ?1 of the
// provider ?3. host.add makes one without a record of the sandbox itself.
const hostOfSandbox = `(id = ?2 AND kind = 'sandbox' AND json_valid(sandbox_json)
	AND json_extract(sandbox_json, '$.sandboxId') = ?1 AND json_extract(sandbox_json, '$.providerId') = ?3)`

// notMarked refuses the same three if that machine is kept as deleted. An old
// record of a deleted sandbox can be without the host that was marked.
const notMarked = `NOT EXISTS (SELECT 1 FROM deleted_machines WHERE host_id = ?2 OR (sandbox_id = ?1 AND provider_id = ?3
	AND EXISTS (SELECT 1 FROM sandbox_instances WHERE id = ?1 AND provider_id = ?3 AND state = 'deleted')))`

// SameMachine reports whether a and b are the same host of the same sandbox.
func SameMachine(a, b protocol.Host) bool {
	return a.ID == b.ID && a.Sandbox != nil && b.Sandbox != nil &&
		a.Sandbox.ProviderID == b.Sandbox.ProviderID && a.Sandbox.SandboxID == b.Sandbox.SandboxID
}

// UpdateSandbox changes a sandbox that has a record or a host. It returns
// ErrNotFound if it was removed, or deleted by its provider.
func (s *Store) UpdateSandbox(ctx context.Context, sb protocol.SandboxInstance) (protocol.SandboxInstance, error) {
	return s.saveSandbox(ctx, sb, hasRow(ctx, `SELECT 1 FROM (SELECT 1 FROM sandbox_instances WHERE id = ?1 AND provider_id = ?3
		UNION SELECT 1 FROM hosts WHERE `+hostOfSandbox+`) WHERE `+notMarked,
		strings.TrimSpace(sb.ID), sb.HostID, string(sb.ProviderID)))
}

// SandboxRemovals counts the sandboxes removed so far, for AddSandbox.
func (s *Store) SandboxRemovals() uint64 { return s.sandboxRemovals.Load() }

// AddSandbox makes or changes a sandbox, as it was found by work that began at
// since. It returns ErrNotFound if it was removed from that host after that, or
// deleted by its provider. With 0, it must never have been removed.
func (s *Store) AddSandbox(ctx context.Context, sb protocol.SandboxInstance, since uint64) (protocol.SandboxInstance, error) {
	return s.saveSandbox(ctx, sb, s.notGone(ctx, sb, since))
}

// notGone checks that sb wasn't removed after since, or deleted by its provider.
func (s *Store) notGone(ctx context.Context, sb protocol.SandboxInstance, since uint64) func(*sqlite.DB) error {
	return func(w *sqlite.DB) error {
		if s.removedSandboxes[[3]string{string(sb.ProviderID), strings.TrimSpace(sb.ID), sb.HostID}] > since {
			return ErrNotFound
		}
		return hasRow(ctx, `SELECT 1 WHERE `+notMarked, strings.TrimSpace(sb.ID), sb.HostID, string(sb.ProviderID))(w)
	}
}

func (s *Store) saveSandbox(ctx context.Context, sb protocol.SandboxInstance, check func(*sqlite.DB) error) (protocol.SandboxInstance, error) {
	sb.ID = strings.TrimSpace(sb.ID)
	if sb.ID == "" {
		return protocol.SandboxInstance{}, fmt.Errorf("%w: sandbox id is required", ErrInvalidInput)
	}
	if sb.ProviderID == "" {
		return protocol.SandboxInstance{}, fmt.Errorf("%w: sandbox providerId is required", ErrInvalidInput)
	}
	if sb.State == "" {
		sb.State = "starting"
	}
	now := nowUTC()
	if sb.CreatedAt.IsZero() {
		sb.CreatedAt = now
	}
	sb.UpdatedAt = now

	labelsJSON, err := marshalOptionalJSON(sb.Labels)
	if err != nil {
		return protocol.SandboxInstance{}, fmt.Errorf("marshal sandbox labels: %w", err)
	}
	metaJSON, err := marshalOptionalJSON(sb.ProviderMeta)
	if err != nil {
		return protocol.SandboxInstance{}, fmt.Errorf("marshal sandbox providerMeta: %w", err)
	}

	err = s.writeIf(ctx, check,
		sqlite.Statement{
			SQL: `INSERT INTO sandbox_instances (
				id, provider_id, host_id, name, state, size, image, snapshot_id,
				platform, arch, work_dir, desktop_url, http_url, ws_url,
				labels_json, provider_meta_json, last_error, created_at, updated_at
			) VALUES (
				?, ?, ?, ?, ?, ?, ?, ?,
				?, ?, ?, ?, ?, ?,
				?, ?, ?, ?, ?
			) ON CONFLICT(id) DO UPDATE SET
				provider_id = excluded.provider_id,
				host_id = excluded.host_id,
				name = excluded.name,
				state = excluded.state,
				size = excluded.size,
				image = excluded.image,
				snapshot_id = excluded.snapshot_id,
				platform = excluded.platform,
				arch = excluded.arch,
				work_dir = excluded.work_dir,
				desktop_url = excluded.desktop_url,
				http_url = excluded.http_url,
				ws_url = excluded.ws_url,
				labels_json = excluded.labels_json,
				provider_meta_json = excluded.provider_meta_json,
				last_error = CASE
					WHEN excluded.state <> 'deleted' AND sandbox_instances.last_error LIKE ? AND excluded.last_error NOT LIKE ?
					THEN sandbox_instances.last_error
					ELSE excluded.last_error
				END,
				updated_at = excluded.updated_at`,
			Args: []any{
				sb.ID, string(sb.ProviderID), sb.HostID, sb.Name, sb.State, sb.Size, sb.Image, sb.SnapshotID,
				sb.Platform, sb.Arch, sb.WorkDir, sb.DesktopURL, sb.HTTPURL, sb.WSURL,
				labelsJSON, metaJSON, sb.LastError, timeToInt64(sb.CreatedAt), timeToInt64(sb.UpdatedAt),
				DeleteFailedPrefix + "%", DeleteFailedPrefix + "%",
			},
		},
	)
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	return s.GetSandbox(ctx, sb.ID)
}

// GetSandbox fetches a single SandboxInstance by ID.
func (s *Store) GetSandbox(ctx context.Context, id string) (protocol.SandboxInstance, error) {
	rows, err := s.readQuery(ctx, `SELECT `+sandboxSelectCols+` FROM sandbox_instances WHERE id = ?`, strings.TrimSpace(id))
	if err != nil {
		return protocol.SandboxInstance{}, err
	}
	if len(rows.Values) == 0 {
		return protocol.SandboxInstance{}, ErrNotFound
	}
	return scanSandbox(rows.Values[0]), nil
}

// ListSandboxes lists sandbox instances, optionally filtered by providerID.
func (s *Store) ListSandboxes(ctx context.Context, providerID protocol.SandboxProviderID) ([]protocol.SandboxInstance, error) {
	query := `SELECT ` + sandboxSelectCols + ` FROM sandbox_instances`
	var args []any
	if providerID != "" {
		query += ` WHERE provider_id = ?`
		args = append(args, string(providerID))
	}
	query += ` ORDER BY updated_at DESC, id ASC`

	rows, err := s.readQuery(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.SandboxInstance, 0, len(rows.Values))
	for _, r := range rows.Values {
		out = append(out, scanSandbox(r))
	}
	return out, nil
}

// DeleteSandbox permanently removes the records of one machine: what it deletes
// has the host ID, the provider and the sandbox ID of h.
func (s *Store) DeleteSandbox(ctx context.Context, h protocol.Host) error {
	found, err := s.deleteSandbox(ctx, h, nil)
	if err == nil && !found {
		return ErrNotFound
	}
	return err
}

func (s *Store) deleteSandbox(ctx context.Context, h protocol.Host, check func(*sqlite.DB) error, more ...sqlite.Statement) (found bool, err error) {
	id := strings.TrimSpace(h.Sandbox.SandboxID)
	args := []any{id, h.ID, string(h.Sandbox.ProviderID)}
	err = s.lockedIf(ctx, check, func(w *sqlite.DB) error {
		results, err := w.Transaction(ctx, append([]sqlite.Statement{
			{SQL: `DELETE FROM hosts WHERE ` + hostOfSandbox, Args: args},
			{SQL: `DELETE FROM sandbox_instances WHERE id = ?1 AND host_id IN ('', ?2) AND provider_id = ?3`, Args: args},
			// The login is on record by the sandbox ID alone. Another machine may need it.
			{SQL: `DELETE FROM settings WHERE key = ?1 || ?2 AND NOT EXISTS (SELECT 1 FROM sandbox_instances WHERE id = ?2)
				AND NOT EXISTS (SELECT 1 FROM hosts WHERE json_valid(sandbox_json) AND json_extract(sandbox_json, '$.sandboxId') = ?2)`,
				Args: []any{sandboxLoginKey, id}},
		}, more...))
		if err != nil {
			return err
		}
		s.removedSandboxes[[3]string{string(h.Sandbox.ProviderID), id, h.ID}] = s.sandboxRemovals.Add(1)
		found = results[1].Changes > 0
		return nil
	})
	return found, err
}

func scanSandbox(r []any) protocol.SandboxInstance {
	sb := protocol.SandboxInstance{
		ID:         asString(r[0]),
		ProviderID: protocol.SandboxProviderID(asString(r[1])),
		HostID:     asString(r[2]),
		Name:       asString(r[3]),
		State:      asString(r[4]),
		Size:       asString(r[5]),
		Image:      asString(r[6]),
		SnapshotID: asString(r[7]),
		Platform:   asString(r[8]),
		Arch:       asString(r[9]),
		WorkDir:    asString(r[10]),
		DesktopURL: asString(r[11]),
		HTTPURL:    asString(r[12]),
		WSURL:      asString(r[13]),
		LastError:  asString(r[16]),
		CreatedAt:  asTime(r[17]),
		UpdatedAt:  asTime(r[18]),
	}
	if s := asString(r[14]); s != "" {
		_ = unmarshalJSONString(s, &sb.Labels)
	}
	if s := asString(r[15]); s != "" {
		_ = unmarshalJSONString(s, &sb.ProviderMeta)
	}
	return sb
}

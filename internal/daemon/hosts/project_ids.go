package hosts

import (
	"bytes"
	"context"
	"fmt"
	"strings"
)

// projectIDs are what a machine calls the hub's projects that it has copies of. The
// connection swaps them, so that the hub sees each project under one ID, and the
// machine sees its own.
type projectIDs struct{ in, out idSwaps }

type idSwaps []idSwap

type idSwap struct{ was, is []byte }

// projectIDFields are the fields that can have the ID of a project. A text, such as a
// message, is in none of them.
var projectIDFields = [][]byte{[]byte(`"projectId":`), []byte(`"id":`), []byte(`"targetProjectId":`), []byte(`"scopeId":`), []byte(`"entityId":`)}

// swap changes IDs in a JSON message without reading it as JSON. Quotes within a
// string are escaped there, so what is found is never a part of one.
func (s idSwaps) swap(msg []byte) []byte {
	for _, id := range s {
		var out []byte
		rest := msg
		for {
			i := bytes.Index(rest, id.was)
			if i < 0 {
				break
			}
			end := i + len(id.was)
			out = append(out, rest[:i]...)
			if isProjectID(rest[:i], rest[end:]) {
				out = append(out, id.is...)
			} else {
				out = append(out, id.was...)
			}
			rest = rest[end:]
		}
		if out != nil {
			msg = append(out, rest...)
		}
	}
	return msg
}

func isProjectID(before, after []byte) bool {
	if bytes.HasSuffix(before, []byte(`\`)) {
		return false // an escaped quote, so the end of a longer string
	}
	if bytes.HasPrefix(after, []byte(":")) {
		return true // the key in a map by project
	}
	for _, field := range projectIDFields {
		if name, ok := bytes.CutSuffix(before, field); ok {
			return !bytes.HasSuffix(name, []byte(`\`))
		}
	}
	return false
}

func (m *Manager) readProjectIDs(ctx context.Context, pc *peerConn) error {
	pc.projectIDsMu.Lock()
	defer pc.projectIDsMu.Unlock()
	ids := &projectIDs{}
	if m.cfg.Store != nil {
		copies, err := m.cfg.Store.ProjectCopiesOn(ctx, pc.hostID)
		if err != nil {
			return fmt.Errorf("hosts: read the projects of %s: %w", pc.hostID, err)
		}
		for _, c := range copies {
			theirs, ours := []byte(`"`+c.CopyID+`"`), []byte(`"`+c.ProjectID+`"`)
			ids.in, ids.out = append(ids.in, idSwap{theirs, ours}), append(ids.out, idSwap{ours, theirs})
		}
	}
	pc.projectIDs.Store(ids)
	return nil
}

// ProjectCopiesChanged has the connection to a machine use the copies that are
// recorded now.
func (m *Manager) ProjectCopiesChanged(ctx context.Context, hostID string) error {
	m.mu.RLock()
	pc := m.peers[strings.TrimSpace(hostID)]
	m.mu.RUnlock()
	if pc == nil {
		return nil
	}
	return m.readProjectIDs(ctx, pc)
}

package hosts

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// projectIDs are what a machine calls the hub's projects that it has copies of. The
// connection swaps them, so that the hub sees each project under one ID, and the
// machine sees its own.
// They belong to the machine, not to one connection, so that a connection that is
// being made uses a copy that is recorded meanwhile.
type projectIDs struct {
	mu  sync.Mutex // held from the read of the copies until they are used
	now atomic.Pointer[projectIDSwaps]
}

type projectIDSwaps struct{ in, out idSwaps }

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

func (m *Manager) readProjectIDs(ctx context.Context, hostID string) (*projectIDs, error) {
	v, _ := m.projectIDs.LoadOrStore(hostID, &projectIDs{})
	ids := v.(*projectIDs)
	ids.mu.Lock()
	defer ids.mu.Unlock()
	swaps := &projectIDSwaps{}
	if m.cfg.Store != nil {
		copies, err := m.cfg.Store.ProjectCopiesOn(ctx, hostID)
		if err != nil {
			return nil, fmt.Errorf("hosts: read the projects of %s: %w", hostID, err)
		}
		for _, c := range copies {
			theirs, ours := []byte(`"`+c.CopyID+`"`), []byte(`"`+c.ProjectID+`"`)
			swaps.in, swaps.out = append(swaps.in, idSwap{theirs, ours}), append(swaps.out, idSwap{ours, theirs})
		}
	}
	ids.now.Store(swaps)
	return ids, nil
}

// ProjectCopiesChanged has the connection to a machine use the copies that are
// recorded now, also if it is still being made or the caller gave up. If they can't be
// read, it closes the connection: the next one reads them or fails.
func (m *Manager) ProjectCopiesChanged(ctx context.Context, hostID string) error {
	limited, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_, err := m.readProjectIDs(limited, strings.TrimSpace(hostID))
	if err != nil {
		_, _ = m.Disconnect(context.WithoutCancel(ctx), hostID)
	}
	return err
}

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"glitched-nova/internal/atomicfile"
	"glitched-nova/internal/ui/state"
)

const (
	// clientUnsentFileName has the messages of this device that the hubs haven't
	// confirmed, and clientUnsentLockName is held by the app that sends them.
	clientUnsentFileName = "client-unsent.json"
	clientUnsentLockName = "client-unsent.lock"
)

var errUnsentElsewhere = errors.New("another copy of Glitched Nova is open, and only that one keeps messages until the hub is back")

// lockUnsent makes this process the one that sends what waits, so that two copies
// of the app don't send it out of order. The system lets go of the lock as the
// process ends.
func lockUnsent(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, clientUnsentLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errUnsentElsewhere
		}
		return nil, err
	}
	return f, nil
}

func readUnsent(path string) (map[string][]state.UnsentMessage, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// A bad entry mustn't hide the others, even in the same conversation.
	var groups map[string]json.RawMessage
	if err := json.Unmarshal(data, &groups); err != nil {
		return nil, err
	}
	kept := make(map[string][]state.UnsentMessage)
	for id, group := range groups {
		var entries []json.RawMessage
		if e := json.Unmarshal(group, &entries); e != nil {
			err = e
			continue
		}
		for _, raw := range entries {
			var m state.UnsentMessage
			if e := json.Unmarshal(raw, &m); e != nil {
				err = e
				continue
			}
			// Never mistake an incomplete launch for a regular message or
			// retry it under a different ID or on an unknown hub.
			p := m.Launch
			if state.IsPendingLaunchID(id) != (p != nil) || p != nil &&
				(p.ID != id || m.CommandID != id || m.HubID == "" || (p.Thread == nil) == (p.Captain == nil)) {
				err = errors.New("invalid saved launch")
				continue
			}
			kept[id] = append(kept[id], m)
		}
	}
	return kept, err
}

func writeUnsent(path string, all map[string][]state.UnsentMessage) error {
	data, err := json.Marshal(all)
	if err != nil {
		return err
	}
	err = atomicfile.Write(path, data, 0o600)
	if err != nil {
		// Its last step comes after the new file is in place. That one counts then:
		// the message would be in the list and still in its message box.
		if now, readErr := os.ReadFile(path); readErr == nil && bytes.Equal(now, data) {
			log.Printf("nova: write unsent messages: %v", err)
			return nil
		}
	}
	return err
}

// keepUnsent gives st the unsent messages kept in dir, and keeps them there from
// now on. A list that can't be read stays under another name.
func keepUnsent(st *state.AppState, dir string) {
	path := filepath.Join(dir, clientUnsentFileName)
	lock, err := lockUnsent(dir)
	if err != nil {
		log.Printf("nova: unsent messages: %v", err)
		st.LoadUnsent(nil, nil, err)
		return
	}
	kept, err := readUnsent(path)
	if err != nil {
		log.Printf("nova: read unsent messages: %v", err)
		aside := fmt.Sprintf("%s.unreadable-%s", path, time.Now().Format("20060102-150405.000"))
		// Keep the original intact until the next successful save. A stop
		// before then must still recover the entries we could read.
		if linkErr := os.Link(path, aside); linkErr != nil {
			_ = lock.Close()
			st.LoadUnsent(nil, nil, fmt.Errorf("the messages kept before can't be read: %w", err))
			return
		}
		st.PushStickyToastAction(state.ToastWarning, "Messages that weren't sent can't be read", "They are kept in "+aside, "OK", func() {})
	}
	st.LoadUnsent(kept, func(all map[string][]state.UnsentMessage) error {
		_ = lock.Fd() // Held as long as the list is in use.
		return writeUnsent(path, all)
	}, nil)
}

const (
	firstHubRetry = 5 * time.Second
	lastHubRetry  = 30 * time.Second
)

// retryForUnsent has connect try again, less and less often, as long as messages
// wait for a hub that the app didn't reach. A connection that was cut comes back by
// itself.
func retryForUnsent(ctx context.Context, st *state.AppState, connect func(context.Context) error, first time.Duration) {
	var (
		mu     sync.Mutex
		timer  *time.Timer
		delay  = first
		wanted time.Time
	)
	st.OnHubWanted = func() {
		mu.Lock()
		defer mu.Unlock()
		if timer != nil || ctx.Err() != nil {
			return
		}
		if time.Since(wanted) > 4*lastHubRetry { // The hub was there in between.
			delay = first
		}
		wanted = time.Now()
		timer = time.AfterFunc(delay, func() {
			mu.Lock()
			timer = nil
			mu.Unlock()
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			_ = connect(ctx) // shown in the window
		})
		delay = min(2*delay, lastHubRetry)
	}
}

// removeUnsentForHub drops what waits for a hub that was removed. An app that is
// open has the list; there, nothing goes to a hub that it doesn't know.
func removeUnsentForHub(dir, hubID string) error {
	path := filepath.Join(dir, clientUnsentFileName)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	lock, err := lockUnsent(dir)
	if errors.Is(err, errUnsentElsewhere) {
		return nil
	} else if err != nil {
		return err
	}
	defer lock.Close()
	all, err := readUnsent(path)
	if err != nil || !state.DropHubUnsent(all, hubID) {
		return err
	}
	return writeUnsent(path, all)
}

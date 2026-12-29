package pages

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// inFlight holds the calls that are on their way, by name. A button whose
// call is under way is off, so a second press posts nothing twice.
type inFlight struct {
	keys map[string]bool
	rev  *ui.Signal[uint64]
}

func (f *inFlight) ensure() {
	if f.rev == nil {
		f.keys, f.rev = make(map[string]bool), ui.NewSignal(uint64(0))
	}
}

// has reports whether the call named key is under way.
func (f *inFlight) has(key string) func() bool {
	f.ensure()
	return func() bool {
		_ = f.rev.Get()
		return f.keys[key]
	}
}

// run makes the call named key, unless it is under way already.
func (f *inFlight) run(st *state.AppState, key string, call func(ctx context.Context) error, onDone func(err error)) {
	f.ensure()
	if f.keys[key] {
		return
	}
	set := func(on bool) {
		f.keys[key] = on
		f.rev.Set(f.rev.Peek() + 1)
	}
	set(true)
	runRPC(st, call, func(err error) {
		set(false)
		if onDone != nil {
			onDone(err)
		}
	})
}

// back returns a value to what it was, unless it has changed again since it
// was tried.
func back[V comparable](cur *V, tried, was V) { state.Back(cur, tried, was) }

// changeIssue shows a change of an issue at once and has the hub make it.
// When the hub refuses, undo takes back what still stands as tried.
func changeIssue(st *state.AppState, id string, change func(*protocol.Issue), undo func(cur *protocol.Issue, tried, was protocol.Issue), method string, params any) {
	find := func() *protocol.Issue {
		if i := slices.IndexFunc(st.Issues, func(x protocol.Issue) bool { return x.ID == id }); i >= 0 {
			return &st.Issues[i]
		}
		return nil
	}
	cur := find()
	if cur == nil {
		return
	}
	was := *cur
	change(cur)
	tried := *cur
	st.Touch(state.DomainData)
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, method, params, nil)
	}, func(err error) {
		if err == nil {
			return
		}
		if cur := find(); cur != nil {
			undo(cur, tried, was)
			st.Touch(state.DomainData)
		}
		st.PushToast(state.ToastError, nonEmpty(was.Code, "Issue")+" was not changed", err.Error())
	})
}

// threadChange is one change of the threads ids. It shows at once; undo
// takes it back on those the hub refused, as far as it still stands.
type threadChange struct {
	change func(*protocol.Thread)
	undo   func(cur *protocol.Thread, tried, was protocol.Thread)
	call   func(ctx context.Context, id string) error
	done   func(n int) // told once, of how many the hub took
	failed string      // e.g. "Not archived"
	gone   bool        // what the hub took is deleted
	// ask, if set, gets the threads the hub refused to delete because their
	// sandboxes would go too. They don't count as failed.
	ask func(ids []string, sandboxes []protocol.SandboxDeletePreview)
}

func (tc threadChange) run(st *state.AppState, ids []string) {
	ok, left := 0, len(ids)
	var lastErr error
	var refused []string
	var sandboxes []protocol.SandboxDeletePreview
	for _, id := range ids {
		var was, tried protocol.Thread
		if th, found := st.FindThread(id); found {
			was = *th
			was.Tags = slices.Clone(th.Tags)
		}
		if tc.change != nil {
			st.UpdateThreadCopies(id, tc.change)
		}
		if th, found := st.FindThread(id); found {
			tried = *th
			tried.Tags = slices.Clone(th.Tags)
		}
		timeout := 15 * time.Second
		if tc.gone {
			timeout = state.SandboxDeleteTimeout
		}
		runRPCWithTimeout(st, timeout, func(ctx context.Context) error { return tc.call(ctx, id) }, func(err error) {
			left--
			if err == nil {
				ok++
				if tc.gone {
					isIt := func(th protocol.Thread) bool { return th.ID == id }
					st.Threads = slices.DeleteFunc(st.Threads, isIt)
					st.Captains = slices.DeleteFunc(st.Captains, isIt)
					st.Touch(state.DomainThreads)
				}
			} else if ask := protocol.SandboxDeletesToConfirm(err); tc.ask != nil && len(ask) > 0 {
				refused = append(refused, id)
				for _, p := range ask {
					if !slices.ContainsFunc(sandboxes, func(have protocol.SandboxDeletePreview) bool { return have.HostID == p.HostID }) {
						sandboxes = append(sandboxes, p)
					}
				}
			} else {
				lastErr = err
				if tc.undo != nil {
					st.UpdateThreadCopies(id, func(th *protocol.Thread) { tc.undo(th, tried, was) })
					st.Touch(state.DomainThreads)
				}
			}
			if left > 0 {
				return
			}
			if ok > 0 && tc.done != nil {
				tc.done(ok)
			}
			if lastErr != nil {
				st.PushToast(state.ToastError, fmt.Sprintf("%s: %d of %d threads", tc.failed, len(ids)-ok-len(refused), len(ids)), lastErr.Error())
			}
			if len(refused) > 0 {
				tc.ask(refused, sandboxes)
			}
		})
	}
	st.Touch(state.DomainThreads)
}

// filterGoesWith clears a filter once what it filters by is gone.
func filterGoesWith(st *state.AppState, filter *ui.Signal[string], there func(string) bool) {
	ui.Watch(func() bool {
		st.Track(state.DomainData)
		cur := filter.Get()
		return cur != "" && !there(cur)
	}, func(gone, _ bool) {
		if gone {
			filter.Set("")
		}
	})
}

// withNewest puts what was just made in front of a list, once: the hub may
// have told of it before it answered.
func withNewest[T any](list []T, made T, id func(T) string) []T {
	out := slices.Clone(list)
	if i := slices.IndexFunc(out, func(x T) bool { return id(x) == id(made) }); i >= 0 {
		out[i] = made
		return out
	}
	return append([]T{made}, out...)
}

package state

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func readPage(seq int64, texts ...string) protocol.MessageListResult {
	res := protocol.MessageListResult{HighSeq: seq}
	for i, text := range texts {
		res.Messages = append(res.Messages, protocol.Message{ID: text, ThreadID: "t", Role: protocol.RoleAssistant, Status: "complete", Text: text, CreatedAt: time.Unix(int64(i+1), 0)})
	}
	return res
}

func TestMessageReadsThatEndLate(t *testing.T) {
	const kept, replaced = "new", "late"
	for name, c := range map[string]struct {
		between func(s *AppState)
		late    protocol.MessageListResult
		want    PageAge
	}{
		"older":        {nil, readPage(89, replaced), PageOld},
		"as new":       {nil, readPage(90, replaced), PageCurrent},
		"newer":        {nil, readPage(91, replaced), PageCurrent},
		"unnumbered":   {nil, readPage(0, replaced), PageCurrent},
		"stream broke": {(*AppState).NoteEventStreamStarted, readPage(91, replaced), PageObsolete},
		"machine is back": {func(s *AppState) {
			s.ApplyHint(protocol.HintEvent{Table: protocol.TableHosts, HostIsBack: true, Scopes: protocol.HintScopes{HostID: "box"}})
		}, readPage(91, replaced), PageObsolete},
		"another machine is back": {func(s *AppState) {
			s.ApplyHint(protocol.HintEvent{Table: protocol.TableHosts, HostIsBack: true, Scopes: protocol.HintScopes{HostID: "other"}})
		}, readPage(91, replaced), PageCurrent},
		"thread moved": {func(s *AppState) { s.UpsertThread(protocol.Thread{ID: "t", HostID: "other"}) }, readPage(91, replaced), PageObsolete},
	} {
		t.Run(name, func(t *testing.T) {
			s := NewAppState(nil)
			s.UpsertThread(protocol.Thread{ID: "t", HostID: "box"})
			late, async := s.StartMessageRead("t"), s.StartMessageReadAsync("t")
			if age := s.StartMessageRead("t").Apply(readPage(90, kept)); age != PageCurrent {
				t.Fatalf("the first page is %v", age)
			}
			if c.between != nil {
				c.between(s)
			}
			if a, b := late.Age(c.late), async.Age(c.late); a != c.want || b != c.want {
				t.Errorf("the late page is %v, and %v off the UI thread; want %v", a, b, c.want)
			}
			late.Apply(c.late)
			want := kept
			if c.want == PageCurrent {
				want = replaced
			}
			if got := s.ActiveMessages["t"]; len(got) != 1 || got[0].Text != want {
				t.Errorf("the chat shows %v, want %q", got, want)
			}
		})
	}
}

// A machine set up again counts from the start. A late page from before that
// must neither win nor keep the pages of the new database away.
func TestLatePageOfAReplacedDatabase(t *testing.T) {
	s := NewAppState(nil)
	s.UpsertThread(protocol.Thread{ID: "t", HostID: "box"})
	before := s.StartMessageRead("t")
	s.NoteEventStreamStarted()
	for _, p := range []struct {
		read MessageRead
		page protocol.MessageListResult
		want PageAge
	}{
		{s.StartMessageRead("t"), readPage(5, "five"), PageCurrent},
		{before, readPage(90, "ninety"), PageObsolete},
		{s.StartMessageRead("t"), readPage(6, "six"), PageCurrent},
	} {
		if got := p.read.Apply(p.page); got != p.want {
			t.Errorf("page %d is %v, want %v", p.page.HighSeq, got, p.want)
		}
	}
	if got := s.ActiveMessages["t"]; len(got) != 1 || got[0].Text != "six" {
		t.Errorf("the chat shows %v", got)
	}
}

// The newest page may have no messages, only what waits in the queue.
func TestOldPageNextToOneWithoutMessages(t *testing.T) {
	s := NewAppState(nil)
	s.UpsertThread(protocol.Thread{ID: "t", HostID: "box"})
	late := s.StartMessageRead("t")
	s.StartMessageRead("t").Apply(protocol.MessageListResult{HighSeq: 90, Queue: []protocol.QueuedMessage{{ID: "q", ThreadID: "t", Text: "later"}}})
	if age := late.Apply(protocol.MessageListResult{HighSeq: 89}); age != PageOld || len(s.QueuedMessages["t"]) != 1 {
		t.Errorf("the late page is %v, and %d messages wait; want %v and 1", age, len(s.QueuedMessages["t"]), PageOld)
	}
}

func TestReadOfARemovedThreadBringsNothingBack(t *testing.T) {
	s := NewAppState(nil)
	th := protocol.Thread{ID: "t", HostID: "box"}
	s.UpsertThread(th)
	unread := s.StartMessageReadAsync("t") // Nothing was read before, so it knows no source.
	read, async := s.StartMessageRead("t"), s.StartMessageReadAsync("t")
	unlisted := s.Threads
	s.Threads = nil
	if age := read.Age(readPage(1, "a")); age != PageCurrent {
		t.Errorf("a page is %v while the list lacks the thread", age)
	}
	s.Threads = unlisted
	s.RemoveThread("t")
	for i, r := range []MessageRead{unread, read, async, s.StartMessageRead("t"), s.StartMessageReadAsync("t")} {
		if age := r.Apply(readPage(90, "a")); age != PageRemoved || len(s.ActiveMessages["t"]) != 0 {
			t.Errorf("read %d is %v and shows %d messages", i, age, len(s.ActiveMessages["t"]))
		}
	}
	s.ShowThreads([]protocol.Thread{th})
	if a, b := read.Age(readPage(90, "a")), s.StartMessageRead("t").Apply(readPage(1, "a")); a != PageObsolete || b != PageCurrent {
		t.Errorf("once the thread is back, the page from before is %v and a new one %v", a, b)
	}
}

// A list can lack a thread for a moment. What was read of it still counts.
func TestReadsWhileTheListLacksTheThread(t *testing.T) {
	s := NewAppState(nil)
	s.UpsertThread(protocol.Thread{ID: "t", HostID: "box"})
	late := s.StartMessageRead("t")
	s.StartMessageRead("t").Apply(readPage(90, "ninety"))
	listed := s.Threads
	s.Threads = nil
	if a, b := late.Apply(readPage(89, "late")), s.StartMessageRead("t").Apply(readPage(92, "new")); a != PageOld || b != PageCurrent {
		t.Errorf("the late page is %v and a new one %v", a, b)
	}
	s.Threads = listed
	if age := late.Apply(readPage(91, "late")); age != PageOld || s.ActiveMessages["t"][0].Text != "new" {
		t.Errorf("once the thread is listed again, the late page is %v, and the chat shows %v", age, s.ActiveMessages["t"])
	}
	s.Threads = nil
	s.ApplyHint(protocol.HintEvent{Table: protocol.TableHosts, HostIsBack: true, Scopes: protocol.HintScopes{HostID: "box"}})
	if age := late.Age(readPage(93, "late")); age != PageObsolete {
		t.Errorf("a page from before a break is %v", age)
	}
}

func TestMessageReadBeforeTheThreadIsListed(t *testing.T) {
	s := NewAppState(nil)
	first, second := s.StartMessageRead("t"), s.StartMessageRead("t")
	s.UpsertThread(protocol.Thread{ID: "t", HostID: "box"})
	if age := first.Apply(readPage(90, "a")); age != PageCurrent {
		t.Errorf("the first page is %v", age)
	}
	if age := s.StartMessageRead("t").Apply(readPage(5, "b")); age != PageCurrent {
		t.Errorf("a page is %v because of one from an unknown machine", age)
	}
	if age := second.Age(readPage(90, "a")); age != PageObsolete {
		t.Errorf("a page of an unknown machine is %v next to one of a known machine", age)
	}
}

func TestMessageReadsOfCopiesAndOtherHubs(t *testing.T) {
	s := NewAppState(nil)
	s.UpsertThread(protocol.Thread{ID: "t", HostID: "box"})
	s.StartMessageRead("t").Apply(readPage(90, "a"))
	copied := readPage(5, "a")
	copied.Cached = true
	if age := s.StartMessageRead("t").Apply(copied); age != PageCurrent {
		t.Errorf("a copy is %v", age)
	}
	if age := s.StartMessageRead("t").Age(readPage(89, "a")); age != PageOld {
		t.Errorf("an older page after a copy is %v", age)
	}
	read, async := s.StartMessageRead("t"), s.StartMessageReadAsync("t")
	s.ResetForHubSwitch()
	s.UpsertThread(protocol.Thread{ID: "t", HostID: "box"})
	if a, b := read.Apply(readPage(91, "a")), async.Apply(readPage(91, "a")); a != PageObsolete || b != PageObsolete || len(s.ActiveMessages["t"]) != 0 {
		t.Errorf("pages of the hub before are %v and %v, and %d messages show", a, b, len(s.ActiveMessages["t"]))
	}
	if age := s.StartMessageRead("t").Apply(readPage(1, "a")); age != PageCurrent {
		t.Errorf("the other hub's first page is %v", age)
	}
}

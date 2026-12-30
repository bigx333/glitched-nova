package pages

import (
	"errors"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
)

// What a field shows, and whether Save would send it, while folders are on
// their way to the hub (CAP-172).
func TestPrefDraftWhileSaving(t *testing.T) {
	refused := errors.New("not a folder")
	for name, run := range map[string]func(d *draftTest){
		"sent once": func(d *draftTest) {
			d.Set("/first ")
			d.save()
			d.want("/first", false)
			d.answer(nil)
			d.want("/first", false)
		},
		"typed on": func(d *draftTest) {
			d.Set("/first")
			d.save()
			d.Set("/second")
			d.answer(nil)
			d.want("/second", true)
		},
		"typed the old one again": func(d *draftTest) {
			d.Set("/first")
			d.save()
			d.Set("/old")
			d.want("/old", true)
			d.answer(nil)
			d.want("/old", true)
		},
		"refused": func(d *draftTest) {
			d.Set("/bad")
			d.save()
			d.answer(refused)
			d.want("/bad", true)
		},
		"one taken, the next refused": func(d *draftTest) {
			d.Set("/first")
			d.save()
			d.Set("/bad")
			d.save()
			d.answer(nil)
			d.want("/bad", false)
			d.answer(refused)
			d.want("/bad", true)
		},
		"changed in another app": func(d *draftTest) {
			d.hubSets("/phone")
			d.want("/phone", false)
			d.Set("/mine")
			d.hubSets("/phone2")
			d.want("/mine", true)
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := &draftTest{t: t, st: state.NewAppState(state.BaseBackend{})}
			d.st.Preferences.WorktreeFolder = "/old"
			d.tt = ui.NewTester(func() {
				d.prefDraft = newPrefDraft(d.st, func() string { return d.st.Preferences.WorktreeFolder })
				ui.TextInput(d.Signal)
			}, 200, 100)
			d.tt.Frame()
			run(d)
		})
	}
}

type draftTest struct {
	*prefDraft
	t       *testing.T
	st      *state.AppState
	tt      *ui.Tester
	waiting []func(error)
}

func (d *draftTest) save() {
	d.send(func(folder string, done func(error)) {
		d.waiting = append(d.waiting, func(err error) {
			if err == nil {
				d.hubSets(folder)
			}
			done(err)
		})
	}, func(error) {})
	d.tt.Frame()
}

func (d *draftTest) hubSets(folder string) {
	d.st.Preferences.WorktreeFolder = folder
	d.st.Touch(state.DomainData)
}

func (d *draftTest) answer(err error) {
	d.waiting[0](err)
	d.waiting = d.waiting[1:]
}

func (d *draftTest) want(text string, edited bool) {
	d.t.Helper()
	d.tt.Frame()
	if d.Peek() != text || d.edited() != edited {
		d.t.Fatalf("the field has %q, edited %v; want %q, %v", d.Peek(), d.edited(), text, edited)
	}
}

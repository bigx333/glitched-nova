package mobile

import (
	"reflect"
	"slices"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
)

// Everything below the root is of one hub. When the phone changes to another,
// the screens and sheets are built anew, so a signal made in a render function
// is gone, and hubForms is emptied. A page that keeps something longer than its
// screen is shown keeps it with perHub, not in a variable or a field of Shell.

// perHub returns the T that a page keeps while the phone is on one hub. fresh
// makes it, at first and again for the next hub. What the user wrote is there
// again once the phone is back on the hub: see keepsDrafts.
func perHub[T any](s *Shell, fresh func() *T) *T {
	key := reflect.TypeFor[T]()
	v, ok := s.kept[key].(*T)
	if !ok {
		if s.kept == nil {
			s.kept = make(map[reflect.Type]any)
		}
		v = fresh()
		s.kept[key] = v
	}
	return v
}

// keepsDrafts is a T of perHub with drafts, by the ID of what they are about.
// They stay with their hub: another one can have something with the same ID.
// onlyDrafts returns a fresh *T that has them, and what is on its way of them,
// and nothing more. It shares them with the old *T, where late answers go.
type keepsDrafts interface{ onlyDrafts() any }

// watchHub drops what belongs to the last hub once another is used. What is
// built with the function it returns is then built anew.
func (s *Shell) watchHub(st *state.AppState) func(build func()) {
	type hub struct {
		id    string // "" until the hubs are loaded
		epoch uint64
	}
	inUse := func() hub { return hub{st.ActiveHub.ID, st.HubEpoch()} }
	at, left := inUse(), ui.NewSignal(0)
	s.picksHub = at.id
	ui.Watch(func() hub {
		_ = st.TrackAll()
		return inUse()
	}, func(now, _ hub) {
		if now.epoch != at.epoch || at.id != "" && now.id != at.id {
			s.leaveHub(st, at.id)
			left.Set(left.Peek() + 1) // after it is empty
		}
		at, s.picksHub = now, now.id
	})
	return func(build func()) { ui.DynamicOn(left.Get, func(int) { build() }) }
}

// leaveHub drops what belongs to the hub with the ID was, except its drafts, and
// brings back those of the hub that is in use now.
func (s *Shell) leaveHub(st *state.AppState, was string) {
	drafts := make(map[reflect.Type]any)
	for key, v := range s.kept {
		if d, ok := v.(keepsDrafts); ok {
			drafts[key] = d.onlyDrafts()
		}
	}
	if s.hubDrafts == nil {
		s.hubDrafts = make(map[string]map[reflect.Type]any)
	}
	s.hubDrafts[was] = drafts
	s.hubForms = hubForms{kept: s.hubDrafts[st.ActiveHub.ID]}
	delete(s.hubDrafts, st.ActiveHub.ID)
	s.ensureMaps()
	s.Refreshing.Set(false)
	s.visualSheetSig.Set(false)
	s.contextSheet.Set(false)
	s.planAccess.open.Set(false)
	s.contents.open.Set(false)
	s.workSheet.Set(false)
	s.gitLookup.forget() // The answer is of this hub.
	s.captainGit.forget()
	s.threadMenu.open.Set(false)
	s.message.leaveHub()
	s.tool.leaveHub()
	s.issues.leaveHub()
	if p := findPage(s.Page.Key); p != nil && p.InThread {
		s.Page = PageRef{} // it is nothing without its thread
	}
	s.Page.ID = ""
	s.pageSig.Set(s.Page)
	s.setPicks(draftPicks{}) // a new chat's machine and project
	s.replaced, s.notedChat = nil, ""
	s.trail = slices.DeleteFunc(s.trail, func(v visited) bool {
		return v.thread != "" || v.issue != "" || v.page.ID != "" || v.last != "" || v.composing
	})
	for i := range s.trail {
		s.trail[i].picks, s.trail[i].scroll = draftPicks{}, nil
	}
	s.ActiveThreadID, s.LastThreadID, s.ComposingNew = "", "", false
	s.placed = false // back doesn't lead to what was open
	s.touch()
}

// hubForms is what the shell's own sheets and forms hold for one hub.
type hubForms struct {
	kept        map[reflect.Type]any     // see perHub
	histories   map[string]*chat.History // of the chats opened
	turnFolds   map[string]*chat.Folds   // of those
	openedFiles map[string]*openFile     // the Files page's, by PageRef.ID

	// Bottom sheets.
	ModelSheetOpen       bool
	AccessSheetOpen      bool
	TodoSheetOpen        bool
	ProjectSheetOpen     bool
	NewCaptainSheetOpen  bool
	SnoozeSheetOpen      bool
	NeedsYouSheetOpen    bool
	SnoozeTargetThreadID string

	// The sheet of the project and host, and what it found.
	ProjectSheetMode        int // 0=Projects, 1=GitHub, 2=Browse / Path, 3=Clone URL
	RemotePathInput         string
	RemoteProjectName       string
	ProjectInitGit          bool
	CloneURLInput           string
	CloneBaseDirInput       string
	ProjectActionBusy       bool
	ProjectActionStatus     string
	ProjectActionIsErr      bool
	ProjectGHQuery          string
	ProjectGHHostID         string
	ProjectGHLoaded         bool
	ProjectGHLoading        bool
	ProjectGHAvailable      bool
	ProjectGHAuthenticated  bool
	ProjectGHAccount        string
	ProjectGHError          string
	ProjectGHRepos          []protocol.GitHubRepo
	ProjectGHCloneBaseDir   string
	ProjectGHScroll         *ui.ScrollState
	ProjectBrowseHostID     string
	ProjectBrowseLoaded     bool
	ProjectBrowseLoading    bool
	ProjectBrowsePath       string
	ProjectBrowseParentPath string
	ProjectBrowseHomePath   string
	ProjectBrowseQuickRoots []string
	ProjectBrowseEntries    []protocol.ProjectDirEntry
	ProjectBrowseError      string
	ProjectBrowseScroll     *ui.ScrollState
	ProjectBrowseShowAll    bool
	ProjectCheckoutsHostID  string
	ProjectCheckoutsLoaded  bool
	ProjectCheckoutsLoading bool
	ProjectCheckouts        []protocol.CheckoutInfo
	ProjectCheckoutsError   string
	ProjectCheckoutsShowAll bool
	ProjectInspectHostID    string
	ProjectInspectPath      string
	ProjectInspectLoading   bool
	ProjectInspectResult    *protocol.ProjectInspectDirResult
	// The numbers of the last requests. An answer to an earlier one doesn't count.
	ProjectGHRequestSeq        int
	ProjectBrowseRequestSeq    int
	ProjectCheckoutsRequestSeq int
	ProjectInspectRequestSeq   int
	addingProject              bool // see addProject
	picksBeforeAdding          *draftPicks
	folderOf                   protocol.Project // see changeFolder
	pathBeforeChanging         string           // typed to add a project
	projectSheetHost           *string          // host browsed in the picker, including "" for this hub
	projectSheetSession        int              // counts the times the sheet was opened, closed or left
	projectAdding              string           // the project that ProjectActionBusy adds
	projectAddingAt            projectPlace     // where that was asked for

	// The form of a new Captain.
	NewCaptainInitialized bool
	NewCaptainTitle       string
	NewCaptainHostID      string
	NewCaptainProjectID   string
	NewCaptainProviderID  string
	NewCaptainModelID     string
	NewCaptainEffort      protocol.ReasoningEffort
	NewCaptainSpeed       protocol.ModelSpeed
	NewCaptainPermission  protocol.PermissionMode
	NewCaptainWork        WorkPick
	NewCaptainBusy        bool
	NewCaptainError       string
	NewCaptainHostProvs   map[string]bool

	// Machines.
	MachinesFetched bool
	MachinesLoading bool
	SandboxBusy     map[string]bool
}

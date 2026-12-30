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
// makes it, at first and again for the next hub. What the user wrote about
// something of the hub can outlive a switch: see keepsDrafts.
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

// keepsDrafts is a T of perHub with drafts that are kept by the ID of what they
// are about, so that they can't be sent for something else. onlyDrafts returns
// a fresh *T that has them and nothing more.
type keepsDrafts interface{ onlyDrafts() any }

// watchHub drops what belongs to the last hub once another is used. What is
// built with the function it returns is then built anew.
func (s *Shell) watchHub(st *state.AppState) func(build func()) {
	hub := ui.NewSignal(st.HubEpoch())
	ui.Watch(func() uint64 {
		_ = st.TrackAll()
		return st.HubEpoch()
	}, func(epoch, _ uint64) {
		if epoch != hub.Peek() {
			s.leaveHub(st)
			hub.Set(epoch) // after it is empty
		}
	})
	return func(build func()) { ui.DynamicOn(hub.Get, func(uint64) { build() }) }
}

func (s *Shell) leaveHub(st *state.AppState) {
	pages := s.kept
	s.hubForms = hubForms{kept: make(map[reflect.Type]any)}
	for key, v := range pages {
		if d, ok := v.(keepsDrafts); ok {
			s.kept[key] = d.onlyDrafts()
		}
	}
	s.ensureMaps()
	s.Refreshing.Set(false)
	s.visualSheetSig.Set(false)
	s.contextSheet.Set(false)
	s.workSheet.Set(false)
	s.gitQuestion++ // The answer is of this hub.
	s.gitAsked = projectFolder{}
	s.syncBoatSignIn(st)
	s.threadMenu.open.Set(false)
	s.issues.leaveHub()
	if p := findPage(s.Page.Key); p != nil && p.InThread {
		s.Page = PageRef{} // it is nothing without its thread
	}
	s.Page.ID = ""
	s.pageSig.Set(s.Page)
	s.setPicks(draftPicks{}) // a new chat's machine and project
	s.replaced = nil
	s.trail = slices.DeleteFunc(s.trail, func(v visited) bool {
		return v.thread != "" || v.issue != "" || v.page.ID != "" || v.last != "" || v.composing
	})
	for i := range s.trail {
		s.trail[i].picks = draftPicks{}
	}
	s.ActiveThreadID, s.LastThreadID, s.ComposingNew = "", "", false
	s.placed = false // back doesn't lead to what was open
	s.touch()
}

// hubForms is what the shell's own sheets and forms hold for one hub.
type hubForms struct {
	kept        map[reflect.Type]any     // see perHub
	histories   map[string]*chat.History // of the chats opened
	openedFiles map[string]*openFile     // the Files page's, by PageRef.ID

	// Bottom sheets.
	ModelSheetOpen       bool
	AccessSheetOpen      bool
	TodoSheetOpen        bool
	ProjectSheetOpen     bool
	NewSandboxSheetOpen  bool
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

	// The form of a new sandbox.
	NewSandboxProvider protocol.SandboxProviderID
	NewSandboxName     string
	NewSandboxSize     string
	NewSandboxRepoURL  string
	NewSandboxBusy     bool
	NewSandboxError    string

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
	NewCaptainBusy        bool
	NewCaptainError       string
	NewCaptainHostProvs   map[string]bool

	// Machines.
	MachinesFetched bool
	MachinesLoading bool
	SandboxBusy     map[string]bool
}

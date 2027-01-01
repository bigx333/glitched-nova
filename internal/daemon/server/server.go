// Package server implements the Nova local daemon (novad) HTTP and WebSocket
// NDJSON RPC server, dual-scope Bearer/ticket authentication, Origin guard,
// per-terminal ordered FIFO lanes, credit-windowed streaming, and handlers for
// all 26 protocol RPC namespaces.
package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/daemon/cliupdate"
	"glitched-nova/internal/daemon/githubissues"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/push"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/runtime/pty"
	"glitched-nova/internal/daemon/runtime/workspace"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/skills"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/sandboxgithub"
)

const (
	// Allow a base64-encoded 50 MiB recording plus the RPC envelope.
	DefaultReadLimit int64 = 68 << 20
	// WSFragmentBytes splits outbound WebSocket messages > 1 MiB across frames.
	WSFragmentBytes = 1 << 20
	// wsPriorityResponseBytes is the payload threshold below which outbound
	// WebSocket frames (control, events, errors, small RPCs) jump ahead of
	// queued bulk responses to prevent head-of-line blocking.
	wsPriorityResponseBytes = 64 << 10
	// wsWriteChunkBytes splits large outbound WebSocket writes into chunks so
	// each chunk proves forward progress on the connection.
	wsWriteChunkBytes = 64 << 10
	// wsWriteStallTimeout closes a server-side WebSocket connection if no write
	// chunk makes forward progress for this long.
	wsWriteStallTimeout = time.Minute
	// wsMaxConsecutiveHighWrites bounds how many small/priority responses can
	// overtake a waiting bulk response before one bulk response is dispatched.
	wsMaxConsecutiveHighWrites = 16
	// WSTicketTTL is the lifetime of a single-use short-lived WebSocket ticket.
	WSTicketTTL = 60 * time.Second
	// MaxAttachmentUploadBytes caps HTTP attachment uploads at 64 MiB. It is
	// protocol.MaxAttachmentBytes, which clients also use to cap downloads,
	// so change it there.
	MaxAttachmentUploadBytes = protocol.MaxAttachmentBytes

	// Credit-windowed PTY streaming limits (T3 Code withOutputWindow).
	PTYWindowMaxChunks = 8
	PTYWindowMaxBytes  = 64 * 1024

	// decideThreadResume replay thresholds (T3 Code ThreadStream).
	ResumeMaxEvents = 128
	ResumeMaxBytes  = 1 << 20

	pairRateWindow        = 60 * time.Second
	pairRateLimitPerIP    = 10
	pairRateMaxIPs        = 1024
	pairMaxConsecFailures = 10
)

// Config configures a standalone or embedded Nova daemon Server.
type Config struct {
	DataDir    string
	ListenAddr string // Defaults to "127.0.0.1:0"
	Version    string // Defaults to "0.1.0-dev"
	BuildID    string
	SocketPath string

	// Optional pre-constructed dependencies (created automatically when nil).
	Store         *store.Store
	Registry      *provider.Registry
	PTY           *pty.Manager
	Git           *git.Runner
	Snapshots     *git.SnapshotManager
	Worktrees     *git.WorktreeManager
	Pulls         *git.PullsClient
	GitHubIssues  *githubissues.Client
	PushGoogle    string // another server than Google's for notifications, in tests
	FS            *workspace.FS
	WatchHub      *workspace.FsWatchHub
	Search        *workspace.SearchService
	Ports         *workspace.PortScanner
	Skills        *workspace.SkillStore
	SkillRegistry *skills.Registry
	Drive         *workspace.DriveStore
	Memory        *workspace.MemoryStore
	MCP           *workspace.MCPHost
	Importer      *provider.Importer
	KeepAwake     *orchestrator.KeepAwakeController
	Hosts         *hosts.Manager
	Sandboxes     *sandbox.Registry
	// SandboxGitHub is set in a managed sandbox, whose git and gh use the
	// login of the hub.
	SandboxGitHub *sandboxgithub.Setup

	// Optional background skill auto-update timing overrides (defaults: 30s initial, 6h periodic).
	SkillAutoUpdateInitialDelay time.Duration
	SkillAutoUpdateInterval     time.Duration

	// Optional CLI update checker configuration & test hooks (defaults: HTTP lookup, 20s initial, 6h periodic).
	CLILookup                  cliupdate.Lookup
	CLIChecker                 *cliupdate.Checker
	DisableCLIUpdateChecker    bool
	CLIUpdateCheckInitialDelay time.Duration
	CLIUpdateCheckInterval     time.Duration
	CLIRunUpdate               func(ctx context.Context, command, env []string) (string, error)
	CLIHomeDir                 string

	// InstallAgy and FindAgy replace the installer and the lookup of
	// Antigravity's CLI on a managed sandbox, for tests.
	InstallAgy func(ctx context.Context) error
	FindAgy    func() error

	// Optional static remote bearer token (accepted via Authorization: Bearer or X-Nova-Token).
	RemoteToken string
	// Optional path to a prebuilt Linux novad binary used when bootstrapping sandboxes.
	NovadBinaryPath string
	// SkipSandboxBootstrap skips bootstrapping novad inside sandboxes on create/start (useful for tests).
	SkipSandboxBootstrap bool
	// SandboxIdleCheckInterval overrides how often the daemon checks idle sandboxes for auto-sleep (default 30s).
	SandboxIdleCheckInterval time.Duration
	// PeerSilence overrides how long a machine may be silent, see hosts.Config.
	PeerSilence time.Duration

	// Optional explicit token pair (rotated on Start into DataDir if nil).
	Tokens *lifecycle.TokenPair
	// Listener is what the server serves on, if set. A daemon has its port, and
	// its lock, before it makes a Server, as that changes files in DataDir.
	Listener net.Listener
	// SkipLock skips acquiring the OS flock (useful for in-process tests).
	SkipLock bool
	// SkipWriteFiles skips writing daemon.json / token files to disk.
	SkipWriteFiles bool
	// AllowEphemeralFallback permits Start to fall back to "127.0.0.1:0" when
	// binding a loopback ListenAddr fails with syscall.EADDRINUSE.
	AllowEphemeralFallback bool
	// StrictListenAddr disables automatic ephemeral loopback fallback even when
	// ListenAddr matches a default Nova loopback port.
	StrictListenAddr bool
	// DisableTailscaleListener disables automatic binding of a companion
	// Tailscale-only TCP listener (<tailscale-ip>:<port>) when listening on
	// loopback on the default prod/dev port.
	DisableTailscaleListener bool
	// OnShutdown is invoked asynchronously when daemon.shutdown or POST /api/shutdown is called.
	OnShutdown func()
	// AccountPool overrides account pool dependencies (clock, upstream
	// client, endpoints, importers) for tests. Store, DataDir, OnChange, and
	// HostNames are always set by the server.
	AccountPool accountpool.ServiceOptions
}

// signIn is who a client signed in as.
type signIn struct {
	scope   protocol.Scope
	tokenID string // of the remote token, or "" for this daemon's own tokens
}

// signInConns has the open connections of each remote token, by its ID.
type signInConns struct {
	mu  sync.Mutex
	end map[string]map[*context.CancelFunc]struct{}
}

// whileSignedIn lets a client in that opens a connection, unless its token is
// revoked. That can be so since it was checked, and a ticket isn't checked
// before. The context ends once the token is revoked, and the caller calls done
// at the end. Whatever stays open with a client's token has to come through here,
// before it is accepted.
func (s *Server) whileSignedIn(ctx context.Context, who signIn) (_ context.Context, done func(), ok bool) {
	ctx, cancel := context.WithCancel(ctx)
	if who.tokenID == "" {
		return ctx, cancel, true
	}
	c := s.signInConns
	c.mu.Lock()
	if c.end == nil {
		c.end = make(map[string]map[*context.CancelFunc]struct{})
	}
	if c.end[who.tokenID] == nil {
		c.end[who.tokenID] = make(map[*context.CancelFunc]struct{})
	}
	c.end[who.tokenID][&cancel] = struct{}{}
	c.mu.Unlock()
	done = func() {
		cancel()
		c.mu.Lock()
		defer c.mu.Unlock()
		if delete(c.end[who.tokenID], &cancel); len(c.end[who.tokenID]) == 0 {
			delete(c.end, who.tokenID)
		}
	}
	// Only now: a token is revoked first, and then endSignIn ends what it finds.
	if holds, err := s.store.RemoteTokenHolds(ctx, who.tokenID); err != nil || !holds {
		done()
		return ctx, func() {}, false
	}
	return ctx, done, true
}

// endSignIn ends the connections of a remote token that was revoked, a moment
// later as the client may have asked for that itself and gets an answer.
func (s *Server) endSignIn(tokenID string) {
	c := s.signInConns
	c.mu.Lock()
	defer c.mu.Unlock()
	for cancel := range c.end[tokenID] {
		time.AfterFunc(300*time.Millisecond, *cancel)
	}
}

type wsTicket struct {
	signIn
	expiresAt time.Time
}

type sandboxSleepInFlight struct {
	done    chan struct{}
	err     error
	stopped bool
}

// Server is the standalone-and-embeddable Nova local daemon server.
type Server struct {
	// The listener, client connections, lock and database survive a sandbox
	// close. Each reopen gets a fresh runtime, just as at daemon startup.
	closeMu     sync.RWMutex
	active      *Server
	draining    chan struct{} // old runtime still owns the store
	closed      sandboxClosure
	reopenTimer *time.Timer
	routes      *http.ServeMux
	calls       sync.WaitGroup

	github       *githubAccess // Lends the hub's GitHub login to sandboxes.
	githubTokens issuedTokens  // Logins this sandbox got from its hub.

	cfg Config

	ownsStore     bool
	store         *store.Store
	registry      *provider.Registry
	pty           *pty.Manager
	git           *git.Runner
	uncommitted   recounts
	snapshots     *git.SnapshotManager
	worktrees     *git.WorktreeManager
	reverts *git.Reverter
	pulls         *git.PullsClient
	issueSync     *githubissues.Syncer
	push          *push.Service
	pushFollows   sync.Once
	signInConns   *signInConns
	fs            *workspace.FS
	watchHub      *workspace.FsWatchHub
	search        *workspace.SearchService
	ports         *workspace.PortScanner
	skills        *workspace.SkillStore
	skillRegistry *skills.Registry
	skillsMu      sync.Mutex // Held while a saved skill's row and copy change.
	drive         *workspace.VersionedDrive
	memory        *workspace.MemoryStore
	mcp           *workspace.MCPHost
	importer      *provider.Importer
	hosts         *hosts.Manager
	sandboxes     *sandbox.Registry

	hostID      string
	process     string // random at each start: a copy of the data has another
	lookupsMu   sync.Mutex
	lookups     map[string]int // that run and don't say which hubs they passed
	hostSecrets *hostSecretStore

	engine    *orchestrator.Engine
	scheduler *orchestrator.Scheduler
	autopilot *orchestrator.PRAutopilot
	pool      *accountpool.Service
	// The pool's usage as the apps were last told, see poolUsageChanged.
	poolUsagePending atomic.Bool
	poolUsageMu      sync.Mutex
	poolUsageSeen    string

	// Lightweight remote resource routing caches (entityID -> hostID) for
	// transparent Hub-Proxy forwarding when callers omit hostId.
	remoteIndexMu      sync.RWMutex
	remoteThreads      map[string]string
	remoteThreadMeta   map[string]protocol.Thread
	threadRoutes       map[string]string
	listedThreads      map[string]listedThread
	wholeLists         map[protocol.ThreadListParams]uint64 // see listedThread
	threadAsks         uint64
	noteListedMu       sync.Mutex // one answer at a time
	disputedThreads    map[string][]string // the machines that have one, see findThread
	threadRecordMu          sync.Mutex    // no thread is put on record and disputed at once
	threadsElsewhereTimeout time.Duration // optional test override; defaults to defaultThreadsElsewhereTimeout
	remoteProjects     map[string]string
	remoteTerms        map[string]string
	remoteReqs         map[string]string
	remoteDriveVolumes   map[string]string
	remoteArtifacts      map[string]string
	remoteVisuals        map[string]remoteVisualOwner
	remoteSubagentOwners map[string]string

	remoteHistorySyncMu      sync.Mutex
	remoteHistorySync        map[remoteHistorySyncKey]*remoteHistorySyncState
	remoteHistoryHosts       map[string]*remoteHistoryHostState
	remoteHistoryPageTimeout time.Duration // optional test override; defaults to defaultRemoteHistoryPageTimeout

	prBodyMu    sync.Mutex
	prBodyLocks map[string]*sync.Mutex

	mu         sync.RWMutex
	started    bool
	ready      atomic.Bool
	shutting   atomic.Bool
	startedAt  time.Time
	lock       *lifecycle.InstanceLock
	tokens     lifecycle.TokenPair
	listener     net.Listener
	tsListener   net.Listener
	tsHTTPServer *http.Server
	httpServer   *http.Server
	addr       string
	tsAddr     string
	httpURL    string
	wsURL      string

	ticketsMu sync.Mutex
	tickets   map[string]wsTicket

	connsMu sync.Mutex
	conns   map[*wsConn]struct{}

	// Per-terminal ordered FIFO goroutine lanes (Zeron pattern) shared across
	// RPC invocations so keystrokes and resizes never reorder.
	termLanesMu sync.Mutex
	termLanes   map[string]*terminalLane

	// PR file viewed state persisted in-memory + settings table.
	prViewedMu sync.Mutex
	prViewed   map[string]map[string]bool

	// Last import scan candidates cached for import.run lookups.
	importMu         sync.Mutex
	importRunMu sync.Mutex // one import at a time
	importCandidates map[string]protocol.ImportCandidate

	// Serializes visual artifact versioning, atomic disk writes, and DB commits.
	visualMu sync.Mutex

	// visualCopies are the running copies of remote visuals; true asks for one
	// more run.
	visualCopyMu sync.Mutex
	visualCopies map[visualCopyJob]bool

	// CLI update checker and per-provider update serialization.
	cliChecker   *cliupdate.Checker
	cliUpdateMu  sync.Mutex
	cliUpdating  map[string]chan struct{}
	cliRunUpdate func(ctx context.Context, command, env []string) (string, error)

	providersLoadedFromCache bool

	newbornCaptainsMu sync.Mutex
	newbornCaptains   map[string]newbornCaptainWatch

	// replyActionLocks serializes presses of one reply action.
	replyActionLocks  *orchestrator.KeyedLock
	folderMoves sync.Mutex // held by a change of a project's folder
	subagentPeerLocks *orchestrator.KeyedLock
	oldCrewHosts      sync.Map // Machines that the log has as too old for joinFrom.
	moves sync.Map // threads that are being moved, to the name of the machine they go to
	placements        *placements
	hubManages        atomic.Bool // a hub made this machine, see onManagedSandbox
	fromHub           hubSettings
	hubAnswers        sync.Mutex // one agentSettingsHere at a time
	lastHubAnswer     int64      // its ReadAt
	readAgentSettings func() provider.AgentSettings
	crewDelivering    sync.Map    // threads elsewhere that reports are on their way to
	knownStarts       sync.Map    // knownStarts by provider
	makingRoom        sync.Map    // crew VMs that go to sleep for another one
	issueChanges      issueSender
	waiting           waitingDelivery
	lastSends         sync.Map // thread ID to the end of the last send that came in

	// sandboxLifecycleLocks serializes start, wake, and idle/stop reconciliation per sandbox.
	sandboxLifecycleLocks *orchestrator.KeyedLock

	sandboxDeleteLocks *orchestrator.KeyedLock
	forgetLocks        *orchestrator.KeyedLock // by host ID, for what is kept from deleted machines
	// accessLocks are held by thread ID while its permission mode changes.
	accessLocks *orchestrator.KeyedLock
	// freshSandboxes holds the hosts of sandboxes made for a launch since this
	// hub started, until anything but that launch uses them. The value is the
	// ID of the launch, or "" if a client runs it.
	freshSandboxes sync.Map

	setupRuns sync.Map // folders where the setup of a project runs now
	sandboxGate    sandboxGate
	issueTakeovers sync.Map // *issueTakeover by host ID

	// deletedMachines holds the sandboxes that are gone but have chats kept here.
	deletedMu       sync.RWMutex
	deletedMachines map[string]protocol.DeletedMachine

	sandboxSleepMu sync.Mutex
	sandboxSleeps  map[string]*sandboxSleepInFlight

	sandboxActivityMu     sync.Mutex
	sandboxPrefMu         sync.Mutex
	sandboxLastActivity   map[string]time.Time
	sandboxLastBusy       map[string]time.Time
	sandboxActivityVer    map[string]uint64
	sandboxLastRenewed    map[string]sandboxRenewal
	metSandboxes          sync.Map // host IDs, see meetSandboxes
	sandboxSeenRunning    sync.Map // time by host ID, see askedWakes
	setupsLookedAt        sync.Map // host IDs, see findOldNovads
	repairsByUse          sync.Map // host ID to whether it is repaired now, see novadNotReached
	reconnects            sync.Map // host ID to a context.CancelFunc, see reconnectRunningSandbox
	novadWatches          sync.Map // *novadWatch by host ID
	novadRepair           chan struct{} // holds a value during repairNovad
	atStepForTest         func(step string)
	sandboxPrefRaisedAt   time.Time
	sandboxPrefRaisedVer  uint64
	beforeIdleStopForTest func(hostID string)

	pairingMu        sync.Mutex
	pairingExpiresAt *time.Time

	pairRedeemMu       sync.Mutex
	pairRateMu         sync.Mutex
	pairAttempts       map[string][]time.Time
	pairConsecFailures int

	cleanupMu     sync.Mutex
	cleanupClosed bool
	cleanupWG     sync.WaitGroup

	bgCtx    context.Context
	bgCancel context.CancelFunc
	launches *launchManager
	serveWG  sync.WaitGroup
}

type newbornCaptainWatch struct {
	id        string
	title     string
	projectID string
}

// New constructs a Server and wires all runtime services, orchestrator, and scheduler.
// Call Start(ctx) to bind the listener, run crash recovery, and begin serving.
func New(cfg Config) (*Server, error) {
	if cfg.DataDir == "" {
		return nil, errors.New("server: DataDir is required")
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:0"
	}
	if cfg.Version == "" {
		cfg.Version = "0.1.0-dev"
	}

	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}

	hostID, err := lifecycle.EnsureHostID(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("ensure host-id: %w", err)
	}

	st := cfg.Store
	ownsStore := false
	if st == nil {
		var err error
		st, err = store.Open(context.Background(), store.Options{DataDir: cfg.DataDir})
		if err != nil {
			return nil, fmt.Errorf("open store: %w", err)
		}
		ownsStore = true
	}

	st.SetLocalHost(hostID)
	reg := cfg.Registry
	if reg == nil {
		reg = provider.NewDefaultRegistry()
	}
	var providersLoadedFromCache bool
	if cfg.DataDir != "" && reg != nil {
		reg.SetCachePath(filepath.Join(cfg.DataDir, "provider-models-cache.json"))
		providersLoadedFromCache = reg.LoadCache()
		marks, err := st.ModelMarks(context.Background())
		if err != nil {
			slog.Error("load the favorite and hidden models", "err", err)
		}
		reg.KeepModelFlags(marks, func(p protocol.ProviderSetModelFlagsParams) ([]protocol.ProviderSetModelFlagsParams, error) {
			return st.MarkModel(context.Background(), p)
		})
	}
	gitRunner := cfg.Git
	if gitRunner == nil {
		gitRunner = git.NewRunner()
	}
	gitRunner.SetDataDir(cfg.DataDir)
	gitRunner.SetPerson(func() git.Person {
		prefs, err := st.GetPreferences(context.Background())
		if err != nil {
			return git.Person{}
		}
		return git.Person{Name: prefs.UserName, Email: prefs.UserEmail}
	})

	snapMgr := cfg.Snapshots
	if snapMgr == nil {
		snapMgr = git.NewSnapshotManager(gitRunner, cfg.DataDir)
	}
	wtMgr := cfg.Worktrees
	if wtMgr == nil {
		wtMgr = git.NewWorktreeManager(gitRunner, cfg.DataDir, "")
	}
	pullsClient := cfg.Pulls
	if pullsClient == nil {
		pullsClient = git.NewPullsClient(gitRunner, git.WithToolLookup(provider.ResolveTool, provider.ToolPATH))
	}
	wtMgr.SetGitHub(pullsClient)
	fsSvc := cfg.FS
	if fsSvc == nil {
		fsSvc = workspace.NewFS(workspace.WithDataDir(cfg.DataDir))
	}
	watchHub := cfg.WatchHub
	if watchHub == nil {
		watchHub = workspace.NewFsWatchHub(workspace.WithWatchDataDir(cfg.DataDir))
	}
	searchSvc := cfg.Search
	if searchSvc == nil {
		searchSvc = workspace.NewSearchService(workspace.WithSearchDataDir(cfg.DataDir))
	}
	portScanner := cfg.Ports
	if portScanner == nil {
		portScanner = workspace.NewPortScanner()
	}
	skillStore := cfg.Skills
	if skillStore == nil {
		if strings.TrimSpace(cfg.DataDir) != "" {
			skillStore = workspace.NewSkillStore(workspace.WithExtraGlobalSkillRoots(filepath.Join(cfg.DataDir, "skills")))
		} else {
			skillStore = workspace.NewSkillStore()
		}
	}
	skillReg := cfg.SkillRegistry
	if skillReg == nil {
		skillReg = skills.NewRegistry(cfg.DataDir)
	}
	driveStore := cfg.Drive
	if driveStore == nil {
		driveStore = workspace.NewDriveStore(cfg.DataDir)
	}
	memStore := cfg.Memory
	if memStore == nil {
		memStore = workspace.NewMemoryStore(cfg.DataDir)
	}
	mcpHost := cfg.MCP
	if mcpHost == nil {
		mcpHost = workspace.NewMCPHost()
	}
	importer := cfg.Importer
	if importer == nil {
		importer = provider.NewImporter()
	}

	engine, err := orchestrator.NewEngine(orchestrator.Config{
		Store:     st,
		Registry:  reg,
		Git:       gitRunner,
		Snapshots: snapMgr,
		Worktrees: wtMgr,
		FS:        fsSvc,
		Drive:     driveStore,
		Memory:    memStore,
		Skills:    skillStore,
		KeepAwake: cfg.KeepAwake,
	})
	if err != nil {
		if ownsStore {
			_ = st.Close()
		}
		return nil, fmt.Errorf("init orchestrator: %w", err)
	}

	ptyMgr := cfg.PTY
	if ptyMgr == nil {
		ptyMgr = pty.NewManager()
	}

	sched := orchestrator.NewScheduler(st, engine)
	autopilot := orchestrator.NewPRAutopilot(engine, orchestrator.PRAutopilotConfig{
		Observer:  pullsClient,
		Publisher: orchestrator.PRGitPublisher{Runner: gitRunner},
		Reviewer:  orchestrator.PRReviewAgent{Engine: engine, Runner: gitRunner, PullsClient: pullsClient},
	})

	sbReg := cfg.Sandboxes
	if sbReg == nil {
		sbReg = sandbox.NewDefaultRegistry(cfg.DataDir)
	}
	hostSec := newHostSecretStore(cfg.DataDir)

	cliChecker := cfg.CLIChecker
	if cliChecker == nil {
		lookup := cfg.CLILookup
		if lookup == nil {
			lookup = cliupdate.HTTP{}
		}
		cliChecker = cliupdate.NewChecker(lookup, filepath.Join(cfg.DataDir, "cli-updates.json"))
	}

	s := &Server{
		signInConns: &signInConns{},
		cfg:                      cfg,
		ownsStore:                ownsStore,
		store:                    st,
		waiting:                  waitingDelivery{sending: map[string]string{}, news: map[string]chan struct{}{}, wakes: map[string]int{}, held: map[string]heldStart{}, answers: map[string]protocol.RequestResolveParams{}, pauses: waitingPauses},
		registry:                 reg,
		pty:                      ptyMgr,
		git:                      gitRunner,
		snapshots:                snapMgr,
		worktrees:                wtMgr,
		reverts: git.NewReverter(gitRunner, func(ctx context.Context, root, rel string, content []byte, expected string) error {
			var err error
			if expected == "" {
				_, err = fsSvc.CreateFile(ctx, root, rel, string(content))
			} else {
				_, err = fsSvc.WriteFile(ctx, root, rel, string(content), expected)
			}
			return err
		}),
		pulls:                    pullsClient,
		fs:                       fsSvc,
		watchHub:                 watchHub,
		search:                   searchSvc,
		ports:                    portScanner,
		skills:                   skillStore,
		skillRegistry:            skillReg,
		drive:                    workspace.NewVersionedDrive(st, driveStore),
		memory:                   memStore,
		mcp:                      mcpHost,
		importer:                 importer,
		sandboxes:                sbReg,
		hostID:                   hostID,
		process:                  uuid.NewString(),
		hostSecrets:              hostSec,
		engine:                   engine,
		scheduler:                sched,
		autopilot:                autopilot,
		lookups:                  make(map[string]int),
		remoteThreads:            make(map[string]string),
		remoteThreadMeta:         make(map[string]protocol.Thread),
		listedThreads:            make(map[string]listedThread),
		wholeLists:               make(map[protocol.ThreadListParams]uint64),
		threadRoutes:             make(map[string]string),
		disputedThreads:          make(map[string][]string),
		remoteProjects:           make(map[string]string),
		remoteTerms:              make(map[string]string),
		remoteReqs:               make(map[string]string),
		remoteDriveVolumes:       make(map[string]string),
		remoteArtifacts:          make(map[string]string),
		remoteVisuals:            make(map[string]remoteVisualOwner),
		visualCopies:             make(map[visualCopyJob]bool),
		remoteSubagentOwners:     make(map[string]string),
		remoteHistorySync:        make(map[remoteHistorySyncKey]*remoteHistorySyncState),
		remoteHistoryHosts:       make(map[string]*remoteHistoryHostState),
		prBodyLocks:              make(map[string]*sync.Mutex),
		tickets:                  make(map[string]wsTicket),
		conns:                    make(map[*wsConn]struct{}),
		termLanes:                make(map[string]*terminalLane),
		prViewed:                 make(map[string]map[string]bool),
		importCandidates:         make(map[string]protocol.ImportCandidate),
		cliChecker:               cliChecker,
		cliUpdating:              make(map[string]chan struct{}),
		cliRunUpdate:             cfg.CLIRunUpdate,
		providersLoadedFromCache: providersLoadedFromCache,
		newbornCaptains:          make(map[string]newbornCaptainWatch),
		replyActionLocks:         orchestrator.NewKeyedLock(),
		subagentPeerLocks:        orchestrator.NewKeyedLock(),
		issueChanges:             issueSender{kept: make(chan struct{}, 1)},
		placements:               newPlacements(),
		sandboxLifecycleLocks:    orchestrator.NewKeyedLock(),
		sandboxDeleteLocks:       orchestrator.NewKeyedLock(),
		novadRepair:              make(chan struct{}, 1),
		forgetLocks:              orchestrator.NewKeyedLock(),
		accessLocks:              orchestrator.NewKeyedLock(),
		deletedMachines:          make(map[string]protocol.DeletedMachine),
		sandboxSleeps:            make(map[string]*sandboxSleepInFlight),
		sandboxLastActivity:      make(map[string]time.Time),
		sandboxLastBusy:          make(map[string]time.Time),
		pairAttempts:             make(map[string][]time.Time),
	}
	s.launches = newLaunchManager(s)
	issuesClient := cfg.GitHubIssues
	if issuesClient == nil {
		issuesClient = githubissues.NewClient(pullsClient)
	}
	s.issueSync = githubissues.NewSyncer(st, issuesClient, githubissues.Hooks{RepoOf: s.gitHubRepoOf, Changed: s.gitHubSyncChanged, Off: s.onManagedSandbox})
	s.push = push.New(st, cfg.DataDir, push.Hooks{Text: s.pushText})
	if cfg.PushGoogle != "" {
		s.push.UseGoogle(cfg.PushGoogle)
	}
	engine.SetOnHint(s.sendIssuesSoon)
	engine.SetOnTurnFiles(s.uncommitted.recount)

	engine.AddOnThreadRunEnd(s.handleEngineThreadRunEnd)
	engine.AddOnThreadRunEnd(s.collectRunArtifacts)
	s.wireRateLimits(cfg.DataDir)

	hostMgr := cfg.Hosts
	if hostMgr == nil {
		hostMgr, err = hosts.NewManager(hosts.Config{
			LocalHostID:     hostID,
			Version:         cfg.Version,
			BuildID:         cfg.BuildID,
			Store:           st,
			LocalGit:        gitRunner,
			LocalWorktrees:  wtMgr,
			EventSink:       s.publishRemoteRealtime,
			EventsMissed:    engine.Hub().HostEventsMissed,
			SecretLookup:    hostSec.Lookup,
			SecretSave:      hostSec.Save,
			SecretSaveToken: hostSec.saveToken,
			SecretDelete:    hostSec.Delete,
			SettleToken:     s.settleSandboxToken,
			Logins:          hostSec.logins,
			LoginProven:     hostSec.loginProven,
			SandboxWaker:    s.wakeSandboxHost,
			PeerSilence:     cfg.PeerSilence,
			SandboxFailure:  whyHostFailed,
			NotReached:      s.novadNotReached,
			HostDeleted:     s.errIfMachineDeleted,
			AskedWakes:      s.askedWakes,
			OnProxyActivity: s.onRemoteProxyActivity,
			EnterHost:       s.enterHost,
			LocalStatus:     s.localHostStatus,
			PeerSession:     s.servePoolRelay,
		})
		if err != nil {
			if ownsStore {
				_ = st.Close()
			}
			return nil, fmt.Errorf("init hosts manager: %w", err)
		}
	}
	s.hosts = hostMgr

	poolOpts := cfg.AccountPool
	poolOpts.Store = st
	poolOpts.DataDir = cfg.DataDir
	poolOpts.HostNames = s.poolHostNames
	var (
		poolAvailMu     sync.Mutex
		poolAvailKnown  bool
		lastPoolServing protocol.PoolAvailability
	)
	poolOpts.OnChange = func() {
		bg := context.Background()
		s.engine.EmitHint(bg, protocol.TableAccountPool, protocol.HintUpdate, "pool", protocol.HintScopes{})
		if s.pool == nil {
			return
		}
		s.poolUsageChanged()
		poolAvailMu.Lock()
		cur := protocol.PoolAvailability{
			Claude: s.pool.CanServe(bg, protocol.PoolProviderClaude),
			Codex:  s.pool.CanServe(bg, protocol.PoolProviderCodex),
		}
		changed := !poolAvailKnown || cur != lastPoolServing
		lastPoolServing = cur
		poolAvailKnown = true
		poolAvailMu.Unlock()
		if changed {
			s.engine.EmitHint(bg, protocol.TableProviders, protocol.HintUpdate, "providers", protocol.HintScopes{})
		}
	}
	if testing.Testing() {
		poolOpts.DisableUsagePolling = true
	}
	poolOpts.OnUsage = s.poolUsageChanged
	poolOpts.OnServed = engine.PoolServed
	s.pool, err = accountpool.NewService(poolOpts)
	if err != nil {
		if ownsStore {
			_ = st.Close()
		}
		return nil, fmt.Errorf("init account pool: %w", err)
	}
	engine.SetAccountPoolRouter(poolRouter{s})
	s.wireGitHubAccess()
	if s.registry != nil {
		s.registry.RateLimits().SetPooledAccounts(s.pool.ServedAccountKey)
	}
	if sbReg != nil {
		sbReg.Logins = st
		sbReg.GetPreferences = st.GetPreferences
	}
	if sbReg != nil && sbReg.BoatOAuth() != nil {
		sbReg.BoatOAuth().SetOnChange(func() {
			if s.engine != nil && !s.shutting.Load() {
				s.engine.EmitHint(context.Background(), protocol.TableSandboxes, protocol.HintUpdate, string(protocol.SandboxProviderBoat), protocol.HintScopes{})
			}
		})
	}

	return s, nil
}

type poolRouter struct{ s *Server }

func (r poolRouter) SessionRouting(ctx context.Context, providerID, threadID string) (env map[string]string, args []string, signature, pool string) {
	env, args, signature, routed := r.s.pool.SessionRouting(ctx, providerID, threadID, r.s.hostID, r.s.poolBaseURL())
	if routed {
		pool = r.s.pool.PoolOf(ctx, providerID)
	}
	return env, args, signature, pool
}

// hubAccountsWait is longer than a hub takes to find a machine that works, see
// meetSandboxes.
var hubAccountsWait = 90 * time.Second

// WaitForAccounts holds the first runs in a sandbox that has just started until
// its hub is there with the accounts. Then a hub that goes away is no reason to
// wait: the pool keeps requests until it is back.
func (r poolRouter) WaitForAccounts(ctx context.Context, adapter provider.ProviderAdapter, threadID string) error {
	s, p := r.s, protocol.PoolProvider(adapter.DriverID())
	if s.cfg.SandboxGitHub == nil || !p.Valid() || s.pool.RelaySeen() || s.pool.CanServe(ctx, p) {
		return nil
	}
	if bypassed, _ := s.store.IsPoolThreadBypassed(ctx, threadID); bypassed {
		return nil
	}
	if enabled, err := s.store.IsPoolProviderRoutingEnabled(ctx, p); err == nil && !enabled {
		return nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, hubAccountsWait)
	defer cancel()
	if s.pool.WaitRelaySeen(waitCtx) == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if info, err := adapter.Probe(ctx); err == nil && info.Authenticated {
		return nil // with a login of its own
	}
	return errors.New("The Nova hub hasn't connected, so its accounts aren't available here. Send the message again once the machine is online.")
}

func (s *Server) poolBaseURL() string {
	s.mu.RLock()
	addr := s.addr
	s.mu.RUnlock()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return ""
	}
	switch strings.Trim(host, "[]") {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func (s *Server) poolHostNames(ctx context.Context) map[string]string {
	local, _ := os.Hostname()
	names := map[string]string{s.hostID: local}
	if hosts, err := s.store.ListHosts(ctx, true); err == nil {
		for _, h := range hosts {
			names[h.ID] = h.Name
		}
	}
	return names
}

// AccountPool returns the account pool service.
func (s *Server) AccountPool() *accountpool.Service { return s.pool }

// Start acquires the optional instance lock, runs startup crash recovery, binds
// the HTTP/WS listener, rotates IPC tokens, writes daemon.json, marks /healthz
// ready, and activates EffectWorkers and the cron Scheduler.
func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("server: already started")
	}

	// Fail closed: refuse to bind a non-loopback address unless remote auth is configured.
	if !lifecycle.IsLoopbackListenAddr(s.cfg.ListenAddr) && !s.hasRemoteAuthConfigured(ctx) {
		s.mu.Unlock()
		return fmt.Errorf("server: refusing to bind non-loopback listen address %q without remote auth enabled", s.cfg.ListenAddr)
	}

	if !s.cfg.SkipLock {
		lk, err := lifecycle.AcquireLock(s.cfg.DataDir)
		if err != nil {
			s.mu.Unlock()
			return err
		}
		s.lock = lk
	}

	if err := s.readClosure(); err != nil {
		if s.lock != nil {
			_ = s.lock.Unlock()
			s.lock = nil
		}
		s.mu.Unlock()
		return err
	}
	if s.closed.Token == "" {
		if err := s.recoverRuntime(ctx); err != nil {
			if s.lock != nil {
				_ = s.lock.Unlock()
				s.lock = nil
			}
			s.mu.Unlock()
			return err
		}
		s.active = s
	}

	// Rotate or install dual IPC tokens.
	var pair lifecycle.TokenPair
	if s.cfg.Tokens != nil {
		pair = *s.cfg.Tokens
		// Stored for local clients only now that the lock is held: a second
		// daemon must not replace the tokens of the one that runs.
		if !s.cfg.SkipWriteFiles {
			if err := lifecycle.WriteTokens(s.cfg.DataDir, pair); err != nil {
				if s.lock != nil {
					_ = s.lock.Unlock()
					s.lock = nil
				}
				s.mu.Unlock()
				return fmt.Errorf("write tokens: %w", err)
			}
		}
	} else if s.cfg.SkipWriteFiles {
		full, err := lifecycle.GenerateToken()
		if err != nil {
			s.mu.Unlock()
			return err
		}
		agent, err := lifecycle.GenerateToken()
		if err != nil {
			s.mu.Unlock()
			return err
		}
		pair = lifecycle.TokenPair{Full: full, Agent: agent}
	} else {
		var err error
		pair, err = lifecycle.RotateTokens(s.cfg.DataDir)
		if err != nil {
			if s.lock != nil {
				_ = s.lock.Unlock()
				s.lock = nil
			}
			s.mu.Unlock()
			return fmt.Errorf("rotate tokens: %w", err)
		}
	}
	s.tokens = pair

	ln, err := s.cfg.Listener, error(nil)
	if ln == nil {
		ln, err = net.Listen("tcp", s.cfg.ListenAddr)
	}
	if err != nil && s.shouldFallbackEphemeralLoopback(err) {
		fallbackLn, fallbackErr := net.Listen("tcp", "127.0.0.1:0")
		if fallbackErr == nil {
			fmt.Fprintf(os.Stderr, "novad: listen %s failed (%v); falling back to %s\n", s.cfg.ListenAddr, err, fallbackLn.Addr().String())
			ln = fallbackLn
			err = nil
		}
	}
	if err != nil {
		if s.lock != nil {
			_ = s.lock.Unlock()
			s.lock = nil
		}
		s.mu.Unlock()
		return fmt.Errorf("listen %s: %w", s.cfg.ListenAddr, err)
	}

	s.listener = ln
	s.addr = ln.Addr().String()
	s.httpURL = "http://" + s.addr
	s.wsURL = "ws://" + s.addr + "/ws"
	s.startedAt = time.Now().UTC()

	port := 0
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
		port = tcpAddr.Port
	}

	s.routes = s.httpRoutes()
	s.httpServer = &http.Server{
		Handler:           http.HandlerFunc(s.serveHTTP),
		ReadHeaderTimeout: 10 * time.Second,
	}

	if !s.cfg.SkipWriteFiles {
		info := lifecycle.DaemonInfo{
			DaemonInfo: s.daemonInfoLocked(),
			Port:       port,
		}
		if err := lifecycle.WriteDaemonInfo(s.cfg.DataDir, info); err != nil {
			_ = ln.Close()
			if s.lock != nil {
				_ = s.lock.Unlock()
				s.lock = nil
			}
			s.mu.Unlock()
			return fmt.Errorf("write daemon.json: %w", err)
		}
	}

	s.started = true
	s.ready.Store(true)
	s.mu.Unlock()

	if s.active != nil {
		s.startRuntime(ctx, port)
	} else {
		s.timeReopen()
	}
	go s.httpServer.Serve(ln)
	return nil
}

func (s *Server) httpRoutes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("POST /api/pair/redeem", s.handlePairRedeem)
	mux.HandleFunc("POST /api/ws-ticket", s.handleWSTicket)
	mux.HandleFunc("POST "+lifecycle.LoginProofPath, func(w http.ResponseWriter, r *http.Request) {
		lifecycle.AnswerLoginProof(w, r, s.hostID, s.loginHashes)
	})
	mux.HandleFunc("GET /ws", s.handleWS)
	mux.HandleFunc("POST /api/attachments", s.handleAttachmentUpload)
	mux.HandleFunc("GET /api/attachments/{id}", s.handleAttachmentDownload)
	mux.HandleFunc("GET /api/visuals/{id}", s.handleVisualDownload)
	mux.HandleFunc("GET /api/artifacts/{threadId}/{sha256}", s.handleArtifactDownload)
	mux.HandleFunc("POST /api/shutdown", s.handleHTTPShutdown)
	mux.Handle(accountpool.RoutePrefix+"/", s.pool.Handler())
	mux.HandleFunc("GET "+accountpool.RelayPath, s.handlePoolRelay)
	if s.cfg.SandboxGitHub != nil {
		mux.HandleFunc("GET "+sandboxgithub.LocalLoginPath, s.handleSandboxGitHubLogin)
	}
	mux.HandleFunc("GET /api/ports/{port}", s.handlePortCarry)
	mux.HandleFunc("GET /api/ports/{port}/{host...}", s.handlePortCarry)

	return mux
}

func (s *Server) recoverRuntime(ctx context.Context) error {
	// Run crash recovery before serving requests.
	if _, err := s.engine.RecoverOnBoot(ctx); err != nil {
		return fmt.Errorf("crash recovery: %w", err)
	}
	if !s.onManagedSandbox() { // Nobody restarts Nova there, or sees it do so.
		if err := s.engine.HoldQueues(ctx); err != nil {
			slog.Warn("hold the queued messages", "error", err)
		}
	}
	if err := s.store.RestoreSandboxManagement(ctx, sandbox.LabelManaged); err != nil {
		slog.Warn("restore sandbox management", "error", err)
	}
	if err := s.store.SettleCrewLinks(ctx); err != nil {
		return fmt.Errorf("settle the starts of crew from before: %w", err)
	}

	return nil
}

func (s *Server) startRuntime(ctx context.Context, port int) {
	bgCtx, bgCancel := context.WithCancel(context.Background())
	s.bgCtx, s.bgCancel = bgCtx, bgCancel
	s.launches.load()
	s.refreshPairingStatus(ctx)
	if err := s.pool.Start(bgCtx); err != nil {
		fmt.Fprintf(os.Stderr, "novad: account pool start failed: %v\n", err)
	}

	// Warm or refresh provider & live CLI model discovery asynchronously on boot.
	// When providers were loaded from disk cache, serve them immediately and refresh
	// live in the background (skipped under testing.Testing() to avoid CLI spawns in unit tests).
	if s.providersLoadedFromCache {
		if !testing.Testing() {
			s.serveWG.Add(1)
			go func() {
				defer s.serveWG.Done()
				probeCtx, cancel := context.WithTimeout(bgCtx, 25*time.Second)
				defer cancel()
				before, _ := s.registry.Providers(probeCtx)
				after, err := s.registry.Refresh(probeCtx)
				if err == nil && bgCtx.Err() == nil && !providerSnapshotsEqual(before, after) {
					s.engine.EmitHint(bgCtx, protocol.TableProviders, protocol.HintUpdate, "all", protocol.HintScopes{})
				}
			}()
		}
	} else {
		s.serveWG.Add(1)
		go func() {
			defer s.serveWG.Done()
			probeCtx, cancel := context.WithTimeout(bgCtx, 25*time.Second)
			defer cancel()
			if _, err := s.registry.Providers(probeCtx); err == nil && bgCtx.Err() == nil {
				s.engine.EmitHint(bgCtx, protocol.TableProviders, protocol.HintUpdate, "providers", protocol.HintScopes{})
			}
		}()
	}

	// Activate outbox workers (resuming replay_safe effects), Captain crew
	// completion reactor, and cron scheduler AFTER /healthz is ready.
	if prefs, perr := s.store.GetPreferences(ctx); perr == nil {
		s.engine.SetKeepAwakeEnabled(prefs.KeepAwake)
		s.setSwitches(prefs)
		if s.worktrees != nil {
			s.worktrees.SetUseRift(prefs.UseRiftWorktrees)
			s.worktrees.SetBranchPrefix(prefs.BranchPref)
			s.worktrees.SetFolder(prefs.WorktreeFolder)
			if stored, err := s.store.ListWorktrees(ctx, protocol.WorktreeListParams{HostID: string(protocol.HostKindLocal), IncludeArchived: true}); err == nil {
				s.worktrees.Adopt(ctx, stored)
			}
		}
	}
	s.engine.StartEffectWorkers(context.Background())
	s.engine.EnableCaptainReactor()
	s.serveWG.Add(2)
	go s.watchSubagentPeers(bgCtx)
	go s.watchCrew(bgCtx)
	_ = s.scheduler.Start(ctx)
	s.autopilot.Start(bgCtx)

	// Background skills auto-updater (initial check after 30s, then every 6h).
	s.serveWG.Add(1)
	go s.runSkillAutoUpdater(bgCtx)

	// Background CLI update checker (check-only, NEVER auto-updates; 20s initial, then every 6h).
	if !s.cfg.DisableCLIUpdateChecker && s.CLIChecker() != nil {
		s.serveWG.Add(1)
		go s.runCLIUpdateChecker(bgCtx)
	}

	// Rehydrate cached thread routing metadata from sleeping/stopped sandboxes so
	// Captains and threads stay routable across daemon restarts without waking containers.
	s.rehydrateCachedSandboxThreads(ctx)
	if err := s.loadDeletedMachines(ctx); err != nil {
		slog.Error("load deleted sandboxes", "err", err)
	}

	s.resumeSubmittedDeletes()
	if err := s.dropLostAnswers(ctx); err != nil {
		slog.Error("answers waiting for a machine", "err", err)
	}
	if waiting, err := s.store.WaitingMessageHosts(ctx); err != nil {
		slog.Error("messages waiting for a machine", "err", err)
	} else {
		for _, hostID := range waiting {
			s.deliverWaiting(hostID)
		}
	}

	// Sandboxes get their time, their connection, and their stop when idle
	// (default 30s tick).
	for _, pass := range []func(context.Context, time.Time){s.renewBoats, s.meetSandboxes, s.findOldNovads, s.reapIdleSandboxesOnce,
		func(ctx context.Context, _ time.Time) { s.restartDeadNovads(ctx, time.Now) }} {
		s.serveWG.Go(func() { s.sandboxLoop(bgCtx, pass) })
	}
	s.serveWG.Go(func() { s.github.watch(bgCtx) })
	s.serveWG.Go(func() { s.recountUncommitted(bgCtx) })
	s.serveWG.Go(func() { s.issueSync.Run(bgCtx) })
	s.serveWG.Go(func() { s.push.Run(bgCtx) })
	s.followForPush()
	if s.cfg.SandboxGitHub != nil {
		s.serveWG.Go(func() { s.followHubGitHub(bgCtx) })
		s.serveWG.Go(func() { s.installMissingAgy(bgCtx) })
	}

	// Advertise non-loopback novad hubs via local mDNS (including Tailscale DNS/IP)
	// so nearby mobile clients automatically discover and pair over Tailscale.
	// When running in default loopback desktop mode on the standard prod/dev port,
	// automatically attach a Tailscale-only companion listener (<ts-ip>:<port>) so
	// simply opening Glitched Nova.app makes the Mac reachable and discoverable
	// on your Tailscale network without exposing LAN/0.0.0.0.
	if !s.cfg.SkipWriteFiles && !testing.Testing() {
		if !lifecycle.IsLoopbackListenAddr(s.cfg.ListenAddr) {
			s.serveWG.Add(1)
			go s.runMDNSAdvertiser(bgCtx, port, true)
		} else if s.shouldAutoBindTailscale(port) {
			s.serveWG.Add(1)
			go s.runTailscaleCompanion(bgCtx, port)
		}
	}

}

func providerSnapshotsEqual(a, b []protocol.ProviderInfo) bool {
	if len(a) != len(b) {
		return false
	}
	norm := func(in []protocol.ProviderInfo) []byte {
		cp := make([]protocol.ProviderInfo, len(in))
		copy(cp, in)
		for i := range cp {
			cp[i].CheckedAt = nil
		}
		raw, _ := json.Marshal(cp)
		return raw
	}
	return bytes.Equal(norm(a), norm(b))
}

func (s *Server) runSkillAutoUpdater(ctx context.Context) {
	defer s.serveWG.Done()

	initDelay := s.cfg.SkillAutoUpdateInitialDelay
	if initDelay <= 0 {
		initDelay = 30 * time.Second
	}
	interval := s.cfg.SkillAutoUpdateInterval
	if interval <= 0 {
		interval = 6 * time.Hour
	}

	timer := time.NewTimer(initDelay)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.runSkillAutoUpdateOnce(ctx)
			timer.Reset(interval)
		}
	}
}

func (s *Server) runSkillAutoUpdateOnce(ctx context.Context) {
	if s.store == nil || s.skillRegistry == nil {
		return
	}
	prefs, err := s.store.GetPreferences(ctx)
	if err != nil || !prefs.AutoUpdateSkills {
		return
	}
	updateCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	res, err := s.updateSkillsForScopes(updateCtx, protocol.SkillUpdateParams{})
	if err == nil && len(res.Updated) > 0 && ctx.Err() == nil {
		s.engine.EmitHint(ctx, protocol.TableSkills, protocol.HintUpdate, "auto-update", protocol.HintScopes{})
	}
}

func (s *Server) goCleanup(fn func()) {
	s.cleanupMu.Lock()
	if s.cleanupClosed || s.shutting.Load() {
		s.cleanupMu.Unlock()
		return
	}
	s.cleanupWG.Add(1)
	s.cleanupMu.Unlock()
	go func() {
		defer s.cleanupWG.Done()
		fn()
	}()
}

// Shutdown gracefully drains HTTP/WS connections, stops PTYs, MCP servers,
// FsWatchHub, scheduler, orchestrator, and store, and releases daemon.lock.
// It returns by the end of ctx, once the hub's own turns have their ends. The
// store and the lock stay open for a writer that takes longer.
func (s *Server) Shutdown(ctx context.Context) error {
	if !s.shutting.CompareAndSwap(false, true) {
		return nil
	}
	s.ready.Store(false)

	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), lifecycle.ShutdownTimeout)
		defer cancel()
	}

	// Close all active WebSocket connections first so HTTP Shutdown returns promptly.
	s.connsMu.Lock()
	activeConns := make([]*wsConn, 0, len(s.conns))
	for c := range s.conns {
		activeConns = append(activeConns, c)
	}
	s.connsMu.Unlock()
	for _, c := range activeConns {
		c.closeNow()
	}

	s.mu.RLock()
	srv := s.httpServer
	lk := s.lock
	s.mu.RUnlock()

	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	if s.reopenTimer != nil {
		s.reopenTimer.Stop()
	}
	var served sync.WaitGroup
	if srv != nil {
		served.Go(func() { _ = srv.Shutdown(ctx) })
	}
	left := s.draining // The close of a sandbox already ends the runtime.
	if s.active != nil {
		left = s.active.stopRuntime(ctx, func() { _ = s.active.engine.Shutdown(ctx) })
	}
	served.Wait()
	if !s.cfg.SkipWriteFiles {
		_ = lifecycle.RemoveDaemonInfo(s.cfg.DataDir)
	}
	release := func() {
		if s.ownsStore && s.store != nil {
			_ = s.store.Close()
		}
		if lk != nil {
			_ = lk.Unlock()
		}
	}
	if left != nil {
		select {
		case <-left:
		case <-ctx.Done():
			slog.Warn("the hub ends before all of its work has")
			go func() {
				<-left
				release()
			}()
			return nil
		}
	}
	release()
	return nil
}

// stopRuntime ends all that works on the store. The order matters: take no new
// work, end and store this hub's own turns with endTurns, and only then wait for
// the rest, with what is left of ctx. The stop of a sandbox can take longer than
// all of it. The channel closes once nothing writes to the store any more.
func (s *Server) stopRuntime(ctx context.Context, endTurns func()) chan struct{} {
	s.cleanupMu.Lock()
	s.cleanupClosed = true
	s.cleanupMu.Unlock()

	var rest sync.WaitGroup
	rest.Go(s.autopilot.Stop)
	rest.Go(func() { _ = s.scheduler.Stop(ctx) })
	if s.sandboxes != nil && s.sandboxes.BoatOAuth() != nil {
		s.sandboxes.BoatOAuth().CancelFlow()
	}

	s.mu.RLock()
	tsSrv := s.tsHTTPServer
	tsLn := s.tsListener
	bgCancel := s.bgCancel
	s.mu.RUnlock()

	if bgCancel != nil {
		bgCancel()
	}
	if tsSrv != nil {
		_ = tsSrv.Close()
	} else if tsLn != nil {
		_ = tsLn.Close()
	}

	endTurns()

	rest.Go(func() { s.pool.Stop(ctx) })
	rest.Go(s.calls.Wait)
	rest.Go(s.serveWG.Wait)
	rest.Go(s.cleanupWG.Wait)
	rested := make(chan struct{})
	go func() {
		rest.Wait()
		s.engine.Wait()
		close(rested)
	}()
	select {
	case <-rested:
	case <-ctx.Done():
	}

	// Drain terminal lanes.
	s.closeTerminalLanes()

	// Shutdown runtime subsystems.
	if s.hosts != nil {
		_ = s.hosts.Close()
		// Boat can archive a running machine while this hub is down. Save
		// the last known chats locally without making a final remote call.
		save := context.WithoutCancel(ctx)
		all, _ := s.store.ListHosts(save, false)
		for _, h := range all {
			if h.Sandbox != nil && h.Sandbox.ProviderID.IsCloudVM() && h.Sandbox.SandboxState == sandbox.StateRunning {
				h.Sandbox.CachedThreads = s.knownBoatThreads(h.ID)
				_, _ = s.store.UpdateHost(save, h)
			}
		}
	}
	if s.pty != nil {
		s.pty.CloseAll()
	}
	if s.mcp != nil {
		s.mcp.CloseAll()
	}
	if s.watchHub != nil {
		s.watchHub.Close()
	}
	return rested
}

// Addr returns the bound TCP address (host:port).
func (s *Server) Addr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.addr
}

// TailscaleAddr returns the bound Tailscale companion TCP address (<ts-ip>:<port>)
// if active, or empty string otherwise.
func (s *Server) TailscaleAddr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.tsAddr
}

// URL returns the daemon's HTTP base URL (e.g. "http://127.0.0.1:28480").
func (s *Server) URL() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.httpURL
}

// WSURL returns the daemon's WebSocket endpoint URL (e.g. "ws://127.0.0.1:28480/ws").
func (s *Server) WSURL() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.wsURL
}

func isDefaultLoopbackListenAddr(addr string) bool {
	if !lifecycle.IsLoopbackListenAddr(addr) {
		return false
	}
	_, portStr, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return false
	}
	return port == lifecycle.DefaultProdPort || port == lifecycle.DefaultDevPort
}

func (s *Server) shouldFallbackEphemeralLoopback(err error) bool {
	if !errors.Is(err, syscall.EADDRINUSE) {
		return false
	}
	if s.cfg.StrictListenAddr || !lifecycle.IsLoopbackListenAddr(s.cfg.ListenAddr) {
		return false
	}
	return s.cfg.AllowEphemeralFallback || isDefaultLoopbackListenAddr(s.cfg.ListenAddr)
}

// Tokens returns the active dual-scope IPC token pair.
func (s *Server) Tokens() lifecycle.TokenPair {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.tokens
}

// Engine returns the underlying orchestration Engine.
func (s *Server) Engine() *orchestrator.Engine { return s.engine }

// Store returns the underlying SQLite Store.
func (s *Server) Store() *store.Store { return s.store }

// Scheduler returns the cron automation Scheduler.
func (s *Server) Scheduler() *orchestrator.Scheduler { return s.scheduler }

// PTY returns the PTY session Manager.
func (s *Server) PTY() *pty.Manager { return s.pty }

// Hosts returns the multi-host federation Manager.
func (s *Server) Hosts() *hosts.Manager { return s.hosts }

// Sandboxes returns the BYOA/K sandbox Registry.
func (s *Server) Sandboxes() *sandbox.Registry { return s.sandboxes }

// HostID returns this daemon's persistent host UUID.
func (s *Server) HostID() string { return s.hostID }

func (s *Server) capabilities() []string {
	caps := []string{"pty", "git", "fs", "search", "ports", "mcp", "hosts", "sandbox", protocol.CapabilityKeepLowerAccess, protocol.CapabilitySandboxDefaultSizes, protocol.CapabilityCrewSandboxProvider, protocol.CapabilityPlanAccess, protocol.CapabilityThreadPulls}
	if s.cfg.SandboxGitHub != nil {
		caps = append(caps, protocol.CapabilitySandboxGitHub)
	}
	return caps
}

func (s *Server) localHostStatus() (activeRuns int, activeTerminals int, capabilities []string) {
	if s.engine != nil {
		activeRuns = s.engine.ActiveRunCount()
	}
	if s.pty != nil {
		for _, sess := range s.pty.List("") {
			if sess.Running {
				activeTerminals++
			}
		}
	}
	return activeRuns, activeTerminals, s.capabilities()
}

func (s *Server) hasRemoteAuthConfigured(ctx context.Context) bool {
	if strings.TrimSpace(s.cfg.RemoteToken) != "" {
		return true
	}
	if s.store != nil {
		if toks, err := s.store.ListRemoteTokens(ctx, false); err == nil && len(toks) > 0 {
			return true
		}
	}
	return false
}

func (s *Server) daemonInfoLocked() protocol.DaemonInfo {
	riftAvailable := false
	if s.worktrees != nil {
		riftAvailable = s.worktrees.RiftAvailable()
	} else {
		_, riftAvailable = git.ResolveRiftBinary("")
	}
	return protocol.DaemonInfo{
		HostID:          s.hostID,
		Platform:        runtime.GOOS,
		Arch:            runtime.GOARCH,
		Capabilities:    s.capabilities(),
		RiftAvailable:   riftAvailable,
		Version:         s.cfg.Version,
		BuildID:         s.cfg.BuildID,
		ProtocolVersion: protocol.ProtocolVersion,
		PID:             os.Getpid(),
		DataDir:         s.cfg.DataDir,
		HTTPURL:         s.httpURL,
		WSURL:           s.wsURL,
		SocketPath:      s.cfg.SocketPath,
		StartedAt:       s.startedAt,
	}
}

func (s *Server) refreshPairingStatus(ctx context.Context) {
	if s.store == nil {
		return
	}
	active, exp, err := s.store.ActivePairingStatus(ctx, time.Now().UTC())
	if err != nil {
		return
	}
	s.pairingMu.Lock()
	if active && exp != nil && !exp.IsZero() {
		t := exp.UTC()
		s.pairingExpiresAt = &t
	} else {
		s.pairingExpiresAt = nil
	}
	s.pairingMu.Unlock()
}

func (s *Server) setPairingExpiry(exp time.Time) {
	if exp.IsZero() {
		return
	}
	u := exp.UTC()
	s.pairingMu.Lock()
	if s.pairingExpiresAt == nil || u.After(*s.pairingExpiresAt) {
		t := u
		s.pairingExpiresAt = &t
	}
	s.pairingMu.Unlock()
	s.resetPairConsecFailures()
}

func remoteIP(remoteAddr string) string {
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(remoteAddr)
}

func pruneTimestamps(times []time.Time, cutoff time.Time) []time.Time {
	kept := times[:0]
	for _, ts := range times {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	return kept
}

func (s *Server) allowPairRedeemAttempt(ip string, now time.Time) bool {
	cutoff := now.Add(-pairRateWindow)

	s.pairRateMu.Lock()
	defer s.pairRateMu.Unlock()

	if _, exists := s.pairAttempts[ip]; !exists && len(s.pairAttempts) >= pairRateMaxIPs {
		for k, times := range s.pairAttempts {
			pruned := pruneTimestamps(times, cutoff)
			if len(pruned) == 0 {
				delete(s.pairAttempts, k)
			} else {
				s.pairAttempts[k] = pruned
			}
		}
		if len(s.pairAttempts) >= pairRateMaxIPs {
			return false
		}
	}

	recent := pruneTimestamps(s.pairAttempts[ip], cutoff)
	if len(recent) >= pairRateLimitPerIP {
		s.pairAttempts[ip] = recent
		return false
	}
	s.pairAttempts[ip] = append(recent, now)
	return true
}

func (s *Server) resetPairConsecFailures() {
	s.pairRateMu.Lock()
	s.pairConsecFailures = 0
	s.pairRateMu.Unlock()
}

func (s *Server) recordPairRedeemFailure(ctx context.Context) {
	s.pairRateMu.Lock()
	s.pairConsecFailures++
	revoke := s.pairConsecFailures >= pairMaxConsecFailures
	s.pairRateMu.Unlock()

	if revoke {
		revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := s.store.RevokeActivePairingCodes(revokeCtx, time.Now().UTC()); err == nil {
			s.pairRateMu.Lock()
			s.pairConsecFailures = 0
			s.pairRateMu.Unlock()
			s.clearPairingExpiry()
		}
	}
}

func (s *Server) clearPairingExpiry() {
	s.pairingMu.Lock()
	s.pairingExpiresAt = nil
	s.pairingMu.Unlock()
}

func (s *Server) activePairingStatus(now time.Time) (bool, *time.Time) {
	s.pairingMu.Lock()
	defer s.pairingMu.Unlock()
	if s.pairingExpiresAt == nil {
		return false, nil
	}
	if !now.Before(*s.pairingExpiresAt) {
		s.pairingExpiresAt = nil
		return false, nil
	}
	t := *s.pairingExpiresAt
	return true, &t
}

func (s *Server) healthStatus() protocol.HealthStatus {
	s.mu.RLock()
	startedAt := s.startedAt
	s.mu.RUnlock()

	now := time.Now().UTC()
	uptime := int64(0)
	if !startedAt.IsZero() {
		uptime = int64(time.Since(startedAt).Seconds())
	}
	activeRuns, activeTerms, caps := s.localHostStatus()
	pairingMode, pairingExpiresAt := s.activePairingStatus(now)
	hostname, _ := os.Hostname()
	return protocol.HealthStatus{
		Ready:            s.ready.Load(),
		HostID:           s.hostID,
		Hostname:         strings.TrimSpace(hostname),
		Platform:         runtime.GOOS,
		Arch:             runtime.GOARCH,
		Capabilities:     caps,
		Version:          s.cfg.Version,
		BuildID:          s.cfg.BuildID,
		ProtocolVersion:  protocol.ProtocolVersion,
		PID:              os.Getpid(),
		UptimeSeconds:    uptime,
		ActiveRuns:       activeRuns,
		ActiveTerminals:  activeTerms,
		PairingMode:      pairingMode,
		PairingExpiresAt: pairingExpiresAt,
		CheckedAt:        now,
	}
}

// --- HTTP Endpoints ---

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	status := s.healthStatus()
	w.Header().Set("Content-Type", "application/json")
	if !status.Ready {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	_ = json.NewEncoder(w).Encode(status)
}

func (s *Server) handlePairRedeem(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
		return
	}
	if !s.allowPairRedeemAttempt(remoteIP(r.RemoteAddr), time.Now().UTC()) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "too many pairing attempts", http.StatusTooManyRequests)
		return
	}
	var p protocol.HostPairRedeemParams
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&p); err != nil {
		http.Error(w, fmt.Sprintf("invalid json body: %v", err), http.StatusBadRequest)
		return
	}
	s.pairRedeemMu.Lock()
	defer s.pairRedeemMu.Unlock()
	res, err := s.redeemPairingCode(r.Context(), p)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			s.recordPairRedeemFailure(r.Context())
			http.Error(w, "pairing code not found", http.StatusNotFound)
		case errors.Is(err, store.ErrPairingCodeExpired):
			s.recordPairRedeemFailure(r.Context())
			http.Error(w, "pairing code expired", http.StatusGone)
		case errors.Is(err, store.ErrPairingCodeRedeemed):
			http.Error(w, "pairing code already redeemed", http.StatusConflict)
		case errors.Is(err, store.ErrInvalidInput):
			s.recordPairRedeemFailure(r.Context())
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

func (s *Server) handleWSTicket(w http.ResponseWriter, r *http.Request) {
	who, ok := s.authenticateBearer(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	tok, err := lifecycle.GenerateToken()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	exp := time.Now().UTC().Add(WSTicketTTL)
	s.ticketsMu.Lock()
	s.pruneExpiredTicketsLocked(time.Now().UTC())
	s.tickets[tok] = wsTicket{signIn: who, expiresAt: exp}
	s.ticketsMu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ticket":    tok,
		"scope":     who.scope,
		"expiresAt": exp,
	})
}

func (s *Server) handleHTTPShutdown(w http.ResponseWriter, r *http.Request) {
	who, ok := s.authenticateBearer(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if who.scope != protocol.ScopeFull {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(protocol.OKResult{OK: true})
	s.triggerAsyncShutdown()
}

func (s *Server) handleAttachmentUpload(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authenticateBearer(r); !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, MaxAttachmentUploadBytes)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		http.Error(w, fmt.Sprintf("invalid multipart form: %v", err), http.StatusBadRequest)
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, fmt.Sprintf("missing file part: %v", err), http.StatusBadRequest)
		return
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, MaxAttachmentUploadBytes+1))
	if err != nil {
		http.Error(w, fmt.Sprintf("read file: %v", err), http.StatusBadRequest)
		return
	}
	if int64(len(data)) > MaxAttachmentUploadBytes {
		http.Error(w, "attachment exceeds maximum size", http.StatusRequestEntityTooLarge)
		return
	}

	threadID := strings.TrimSpace(r.FormValue("threadId"))
	filename := "attachment"
	mimeType := "application/octet-stream"
	if header != nil {
		if header.Filename != "" {
			filename = filepath.Base(header.Filename)
		}
		if ct := header.Header.Get("Content-Type"); ct != "" {
			mimeType = ct
		}
	}
	if mimeType == "application/octet-stream" && len(data) > 0 {
		mimeType = http.DetectContentType(data)
	}

	att, err := s.drive.SaveAttachment(threadID, filename, mimeType, data)
	if err != nil {
		http.Error(w, fmt.Sprintf("store attachment blob: %v", err), http.StatusInternalServerError)
		return
	}
	att.URL = "/api/attachments/" + att.ID

	persisted, err := s.store.CreateAttachment(r.Context(), att)
	if err != nil {
		http.Error(w, fmt.Sprintf("persist attachment metadata: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(persisted)
}

var safeInlineAttachmentTypes = map[string]bool{
	"image/png":       true,
	"image/jpeg":      true,
	"image/webp":      true,
	"image/gif":       true,
	"text/plain":      true,
	"application/pdf": true,
}

func (s *Server) handleAttachmentDownload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if _, ok := s.authenticateBearer(r); !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		http.Error(w, "missing attachment id", http.StatusBadRequest)
		return
	}
	att, err := s.store.GetAttachment(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "attachment not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	data, err := s.attachmentData(att)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.Error(w, "attachment blob not found", http.StatusNotFound)
			return
		}
		http.Error(w, "read attachment blob: "+err.Error(), http.StatusInternalServerError)
		return
	}

	ct := att.MimeType
	if ct == "" {
		ct = "application/octet-stream"
	}
	mediaType, _, parseErr := mime.ParseMediaType(ct)
	disposition := "attachment"
	if parseErr != nil {
		ct = "application/octet-stream"
	} else if safeInlineAttachmentTypes[strings.ToLower(mediaType)] {
		disposition = "inline"
	}

	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if att.Filename != "" {
		w.Header().Set("Content-Disposition", fmt.Sprintf("%s; filename=%q", disposition, filepath.Base(att.Filename)))
	} else {
		w.Header().Set("Content-Disposition", disposition)
	}
	_, _ = w.Write(data)
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	// 1. Strict Origin guard: reject any foreign browser Origin before upgrading.
	if !isAllowedOrigin(r.Header.Get("Origin")) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}

	// 2. Authenticate via Authorization: Bearer, single-use ?ticket=, or Sec-WebSocket-Protocol.
	who, subprotocol, ok := s.authenticateWS(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	signedIn, done, ok := s.whileSignedIn(context.Background(), who)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	defer done()

	acceptOpts := &websocket.AcceptOptions{
		InsecureSkipVerify: true, // Origin was explicitly validated above.
	}
	if subprotocol != "" {
		acceptOpts.Subprotocols = []string{subprotocol}
	}

	conn, err := websocket.Accept(w, r, acceptOpts)
	if err != nil {
		return
	}
	conn.SetReadLimit(DefaultReadLimit)

	wc := newWSConn(s, conn, who.scope)
	wc.tokenID = who.tokenID
	defer context.AfterFunc(signedIn, func() { wc.closeWith("signed out") })()
	if who.scope == protocol.ScopeAgent {
		wc.agentThread = lifecycle.VerifyAgentThreadProof(r.Header.Get(lifecycle.AgentThreadHeader), s.Tokens().Full)
	}
	if srv, ok := r.Context().Value(tsCompanionCtxKey{}).(*http.Server); ok {
		wc.companionSrv = srv
	}
	// Shutdown closes only the connections that it finds here.
	s.mu.RLock()
	s.connsMu.Lock()
	refused := s.shutting.Load() || (wc.companionSrv != nil && s.tsHTTPServer != wc.companionSrv)
	if !refused {
		s.conns[wc] = struct{}{}
	}
	s.connsMu.Unlock()
	s.mu.RUnlock()
	if refused {
		wc.closeNow()
		wc.cleanup()
		return
	}

	defer func() {
		s.connsMu.Lock()
		delete(s.conns, wc)
		s.connsMu.Unlock()
		wc.cleanup()
	}()

	wc.readLoop()
}

func (s *Server) validateToken(ctx context.Context, headerOrToken string) (signIn, bool) {
	headerOrToken = strings.TrimSpace(headerOrToken)
	if headerOrToken == "" {
		return signIn{}, false
	}
	// 1. Local rotated ipc-token / ipc-token-agent.
	if scope, ok := lifecycle.ValidateTokenScope(headerOrToken, s.Tokens()); ok {
		return signIn{scope: scope}, true
	}
	// 2. Configured static RemoteToken.
	if strings.TrimSpace(s.cfg.RemoteToken) != "" && lifecycle.ValidateRemoteToken(headerOrToken, s.cfg.RemoteToken) {
		return signIn{scope: protocol.ScopeFull}, true
	}
	// 3. Persisted hashed remote tokens in SQLite.
	if s.store != nil {
		raw := extractRawAuthToken(headerOrToken)
		if raw != "" {
			validate := s.store.ValidateRemoteToken
			if s.closeMu.TryRLock() {
				defer s.closeMu.RUnlock()
				if s.closed.Token != "" {
					validate = s.store.CheckRemoteToken
				}
			} else {
				validate = s.store.CheckRemoteToken
			}
			if rec, ok, err := validate(ctx, raw); err == nil && ok {
				scope := rec.Scope
				if scope == "" {
					scope = protocol.ScopeFull
				}
				return signIn{scope, rec.ID}, true
			}
		}
	}
	return signIn{}, false
}

// loginHashes are those of all logins that validateToken accepts.
func (s *Server) loginHashes(ctx context.Context) (hashes []string, err error) {
	if s.store != nil {
		hashes, err = s.store.RemoteTokenHashes(ctx)
	}
	tokens := s.Tokens()
	for _, token := range []string{tokens.Full, tokens.Agent, s.cfg.RemoteToken} {
		if strings.TrimSpace(token) != "" {
			hashes = append(hashes, lifecycle.HashToken(token))
		}
	}
	return hashes, err
}

func extractRawAuthToken(headerOrToken string) string {
	s := strings.TrimSpace(headerOrToken)
	if s == "" {
		return ""
	}
	if len(s) >= 7 && strings.EqualFold(s[:7], "Bearer ") {
		return strings.TrimSpace(s[7:])
	}
	if strings.ContainsAny(s, " \t") {
		return ""
	}
	return s
}

func (s *Server) authenticateBearer(r *http.Request) (signIn, bool) {
	// Accept BOTH X-Nova-Token and Authorization: Bearer <token> so Nova works
	// seamlessly behind reverse proxies that reserve Authorization for proxy auth.
	if xTok := strings.TrimSpace(r.Header.Get("X-Nova-Token")); xTok != "" {
		if who, ok := s.validateToken(r.Context(), xTok); ok {
			return who, true
		}
	}
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
		if who, ok := s.validateToken(r.Context(), auth); ok {
			return who, true
		}
	}
	return signIn{}, false
}

func (s *Server) authenticateWS(r *http.Request) (signIn, string, bool) {
	if who, ok := s.authenticateBearer(r); ok {
		return who, "", true
	}
	if ticket := strings.TrimSpace(r.URL.Query().Get("ticket")); ticket != "" {
		if who, ok := s.consumeTicket(ticket); ok {
			return who, "", true
		}
		return signIn{}, "", false
	}
	// Support browser Sec-WebSocket-Protocol ticket/bearer negotiation.
	for _, raw := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, part := range strings.Split(raw, ",") {
			p := strings.TrimSpace(part)
			if strings.HasPrefix(p, "nova-ticket.") {
				if who, ok := s.consumeTicket(strings.TrimPrefix(p, "nova-ticket.")); ok {
					return who, p, true
				}
			}
			if strings.HasPrefix(p, "nova-bearer.") {
				if who, ok := s.validateToken(r.Context(), strings.TrimPrefix(p, "nova-bearer.")); ok {
					return who, p, true
				}
			}
		}
	}
	return signIn{}, "", false
}

func (s *Server) consumeTicket(ticket string) (signIn, bool) {
	now := time.Now().UTC()
	s.ticketsMu.Lock()
	defer s.ticketsMu.Unlock()
	t, ok := s.tickets[ticket]
	if !ok {
		return signIn{}, false
	}
	delete(s.tickets, ticket) // Single-use: burn immediately.
	if now.After(t.expiresAt) {
		return signIn{}, false
	}
	return t.signIn, true
}

func (s *Server) pruneExpiredTicketsLocked(now time.Time) {
	for k, v := range s.tickets {
		if now.After(v.expiresAt) {
			delete(s.tickets, k)
		}
	}
}

// isAllowedOrigin permits empty origins (non-browser CLI/Go clients) and
// loopback / native app-scheme origins, rejecting all foreign web origins.
func isAllowedOrigin(origin string) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "nova", "glitched-nova", "mygo", "wails":
		return true
	case "http", "https":
		host := strings.ToLower(u.Hostname())
		return host == "127.0.0.1" || host == "localhost" || host == "::1"
	default:
		return false
	}
}

func (s *Server) triggerAsyncShutdown() {
	if s.cfg.OnShutdown != nil {
		go s.cfg.OnShutdown()
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), lifecycle.ShutdownTimeout)
		defer cancel()
		_ = s.Shutdown(ctx)
	}()
}

// --- Per-Terminal Ordered FIFO Lanes (Zeron Pattern) ---

type terminalLane struct {
	ch     chan func()
	doneCh chan struct{}
}

func (s *Server) enqueueTerminalOp(terminalID string, fn func()) {
	if terminalID == "" {
		fn()
		return
	}
	s.termLanesMu.Lock()
	lane, ok := s.termLanes[terminalID]
	if !ok {
		lane = &terminalLane{
			ch:     make(chan func(), 256),
			doneCh: make(chan struct{}),
		}
		s.termLanes[terminalID] = lane
		go func(l *terminalLane) {
			for {
				select {
				case op, open := <-l.ch:
					if !open {
						return
					}
					op()
				case <-l.doneCh:
					return
				}
			}
		}(lane)
	}
	s.termLanesMu.Unlock()

	select {
	case lane.ch <- fn:
	case <-lane.doneCh:
		fn()
	}
}

func (s *Server) closeTerminalLanes() {
	s.termLanesMu.Lock()
	lanes := s.termLanes
	s.termLanes = make(map[string]*terminalLane)
	s.termLanesMu.Unlock()
	for _, l := range lanes {
		close(l.doneCh)
	}
}

// --- Credit-Windowed Output Flow Control (T3 Code withOutputWindow) ---

// hasOutputWindow says whether the reader of a stream of method has to
// acknowledge every item.
func hasOutputWindow(method string) bool { return method == protocol.MethodTerminalAttach }

// lateItem is an item of a stream with an output window. Once the viewer has room
// for it, sending may replace it; ok is false if it stays.
type lateItem struct {
	item    any
	sending func() (item any, ok bool)
}

type outputWindow struct {
	maxChunks int
	maxBytes  int

	mu            sync.Mutex
	pendingChunks int
	pendingBytes  int
	chunkSizes    []int
	notifyCh      chan struct{}
}

func newOutputWindow(maxChunks, maxBytes int) *outputWindow {
	return &outputWindow{
		maxChunks: maxChunks,
		maxBytes:  maxBytes,
		notifyCh:  make(chan struct{}, 1),
	}
}

func (w *outputWindow) acquire(ctx context.Context, chunkBytes int) error {
	for {
		w.mu.Lock()
		withinChunks := w.maxChunks <= 0 || w.pendingChunks < w.maxChunks
		withinBytes := w.maxBytes <= 0 || w.pendingBytes == 0 || w.pendingBytes+chunkBytes <= w.maxBytes
		if withinChunks && withinBytes {
			w.pendingChunks++
			w.pendingBytes += chunkBytes
			w.chunkSizes = append(w.chunkSizes, chunkBytes)
			w.mu.Unlock()
			return nil
		}
		w.mu.Unlock()

		select {
		case <-w.notifyCh:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (w *outputWindow) ack(credits int) {
	if credits <= 0 {
		return
	}
	w.mu.Lock()
	for i := 0; i < credits && len(w.chunkSizes) > 0; i++ {
		sz := w.chunkSizes[0]
		w.chunkSizes = w.chunkSizes[1:]
		w.pendingChunks--
		w.pendingBytes -= sz
	}
	if w.pendingChunks < 0 {
		w.pendingChunks = 0
	}
	if w.pendingBytes < 0 {
		w.pendingBytes = 0
	}
	w.mu.Unlock()

	select {
	case w.notifyCh <- struct{}{}:
	default:
	}
}

// --- WebSocket NDJSON RPC Connection ---

type activeStream struct {
	cancel   context.CancelFunc
	detached bool // keeps running when the client disconnects
	window *outputWindow
}

type wsQueuedWrite struct {
	ctx     context.Context
	payload []byte
	done    chan error // buffered 1
}

type wsConn struct {
	server       *Server
	conn         *websocket.Conn
	scope        protocol.Scope
	agentThread  string // The thread an agent proved to work for, or "".
	companionSrv *http.Server
	tokenID      string                 // see signIn

	ctx    context.Context
	cancel context.CancelFunc

	writeMu      sync.Mutex
	writeHigh    []*wsQueuedWrite
	writeBulk    []*wsQueuedWrite
	writeRunning bool
	writeClosed  bool
	writeStall   time.Duration
	writeFn      func(ctx context.Context, payload []byte) error // test hook

	streamsMu sync.Mutex
	streams   map[uint64]*activeStream

	wg sync.WaitGroup
}

func newWSConn(s *Server, conn *websocket.Conn, scope protocol.Scope) *wsConn {
	ctx, cancel := context.WithCancel(context.Background())
	return &wsConn{
		server:  s,
		conn:    conn,
		scope:   scope,
		ctx:     ctx,
		cancel:  cancel,
		streams: make(map[uint64]*activeStream),
	}
}

func (c *wsConn) closeNow() { c.closeWith("server shutting down") }

func (c *wsConn) closeWith(reason string) {
	c.cancel()
	_ = c.conn.Close(websocket.StatusGoingAway, reason)
}

func (c *wsConn) cleanup() {
	c.cancel()
	// Prevent detached RPCs from admitting new writer goroutines into c.wg
	// once cleanup begins waiting.
	c.writeMu.Lock()
	c.writeClosed = true
	c.writeMu.Unlock()
	c.streamsMu.Lock()
	for id, st := range c.streams {
		if !st.detached {
			st.cancel()
		}
		delete(c.streams, id)
	}
	c.streamsMu.Unlock()
	c.wg.Wait()
	_ = c.conn.CloseNow()
}

func (c *wsConn) readLoop() {
	for {
		_, data, err := c.conn.Read(c.ctx)
		if err != nil {
			return
		}
		for _, line := range bytes.Split(data, []byte("\n")) {
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				continue
			}
			var req protocol.Request
			if err := json.Unmarshal(line, &req); err != nil {
				_ = c.sendResponse(protocol.NewErrorResponse(0, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "malformed json frame", false)))
				continue
			}
			c.handleFrame(req)
		}
	}
}

func (c *wsConn) handleFrame(req protocol.Request) {
	// Cancellation frame.
	if req.Cancel {
		c.streamsMu.Lock()
		if st, ok := c.streams[req.ID]; ok {
			st.cancel()
			delete(c.streams, req.ID)
		}
		c.streamsMu.Unlock()
		return
	}

	// Credit-window ACK frame.
	if req.Ack > 0 && req.Method == "" {
		c.streamsMu.Lock()
		if st, ok := c.streams[req.ID]; ok && st.window != nil {
			st.window.ack(req.Ack)
		}
		c.streamsMu.Unlock()
		return
	}

	// Enforce per-method scope authorization.
	required := protocol.RequiredScope(req.Method)
	if required == protocol.ScopeFull && c.scope != protocol.ScopeFull {
		_ = c.sendResponse(protocol.NewErrorResponse(req.ID, protocol.NewRPCError(
			protocol.ErrCodeForbidden,
			fmt.Sprintf("method %q requires full scope (current scope: %s)", req.Method, c.scope),
			false,
		)))
		return
	}

	if req.Method == methodSandboxClose {
		c.wg.Go(c.unary(nil, req))
		return
	}
	root := c.server
	if !root.closeMu.TryRLock() {
		_ = c.sendResponse(protocol.NewErrorResponse(req.ID, errSandboxClosed()))
		return
	}
	defer root.closeMu.RUnlock()
	if root.shutting.Load() {
		return
	}
	if root.draining != nil {
		_ = c.sendResponse(protocol.NewErrorResponse(req.ID, errSandboxClosed()))
		return
	}
	s := root.active
	if s == nil {
		c.readClosed(req)
		return
	}
	s.calls.Add(1)
	// Route terminal.write and terminal.resize through per-terminal ordered FIFO lanes.
	if req.Method == protocol.MethodTerminalWrite || req.Method == protocol.MethodTerminalResize {
		termID := extractTerminalID(req.Params)
		c.wg.Add(1)
		run := c.unary(s, req)
		s.enqueueTerminalOp(termID, func() {
			defer c.wg.Done()
			run()
		})
		return
	}

	// Streaming endpoints.
	if isStreamingMethod(req.Method) {
		c.startStream(s, req)
		return
	}

	run := c.unary(s, req)
	if c.scope != protocol.ScopeAgent && (req.Method == protocol.MethodMessageSend || req.Method == protocol.MethodMessageSteer) {
		run = s.inSendOrder(req, run)
	}

	// Work a client asked for is finished even if the client disconnects.
	if outlivesConnection(req.Method) {
		go run()
		return
	}

	// Standard unary RPCs run concurrently.
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		run()
	}()
}

type rpcScopeContextKey struct{}

func withRPCScope(ctx context.Context, scope protocol.Scope) context.Context {
	return context.WithValue(ctx, rpcScopeContextKey{}, scope)
}

// startedBy tells whose a message is: automatic if an agent calls, else what the
// hub says that passes it on, if one does, else the user's.
func startedBy(ctx context.Context, said protocol.RunStarter) protocol.RunStarter {
	if rpcScopeFromContext(ctx) == protocol.ScopeAgent {
		return protocol.RunByItself
	}
	return cmp.Or(said, protocol.RunByUser)
}

func rpcScopeFromContext(ctx context.Context) protocol.Scope {
	if v, ok := ctx.Value(rpcScopeContextKey{}).(protocol.Scope); ok && v != "" {
		return v
	}
	return protocol.ScopeFull
}

// unary registers req, so that a cancel frame right behind it finds it, and
// returns the function that runs it.
func (c *wsConn) unary(s *Server, req protocol.Request) func() {
	detached := outlivesConnection(req.Method)
	base := c.ctx
	if detached {
		base = s.bgCtx
	}
	reqCtx, cancel := context.WithCancel(withAgentThread(withRPCScope(base, c.scope), c.agentThread))
	c.streamsMu.Lock()
	c.streams[req.ID] = &activeStream{cancel: cancel, detached: detached}
	c.streamsMu.Unlock()

	return func() {
		defer func() {
			c.streamsMu.Lock()
			delete(c.streams, req.ID)
			c.streamsMu.Unlock()
			cancel()
		}()
		if s == nil {
			res, err := c.server.changeClosure(reqCtx, req)
			c.reply(reqCtx, req, res, err)
			return
		}
		defer s.calls.Done()
		defer context.AfterFunc(s.bgCtx, cancel)()
		c.runUnary(s, reqCtx, req)
	}
}

// Only Git writes and rollbacks need the app to check what happened after a lost reply.
// Older apps and sandboxes rely on internal for reads and queued messages.
func unaryRPCError(req protocol.Request, err error) *protocol.RPCError {
	if client.ConnectionLost(err) && !errors.Is(err, client.ErrNotSent) && isGitWrite(req) {
		return protocol.NewRPCError(protocol.ErrCodeOutcomeUnknown, err.Error(), false)
	}
	return mapRPCError(err)
}

func isGitWrite(req protocol.Request) bool {
	switch req.Method {
	case protocol.MethodGitCommit, protocol.MethodGitCommitFiles, protocol.MethodGitPush,
		protocol.MethodPRCreate, protocol.MethodPRPushCreate, protocol.MethodPRComment,
		protocol.MethodPRReview, protocol.MethodPRMerge, protocol.MethodPRMergeSeen,
		protocol.MethodPRAutopilotSet, protocol.MethodPRAutopilotTrigger,
		protocol.MethodThreadRollback, protocol.MethodThreadRollbackUndo:
		return true
	case protocol.MethodPRAction:
		p, err := decodeParams[protocol.PRActionParams](req.Params)
		return err == nil && !strings.EqualFold(p.Action, "refresh")
	}
	return false
}

func (c *wsConn) runUnary(s *Server, reqCtx context.Context, req protocol.Request) {
	reqCtx, looked := s.withRequestVia(context.WithValue(reqCtx, wsConnContextKey{}, c), req)
	var res any
	var err error
	done := false
	if c.scope != protocol.ScopeFull {
		var mayAct func() error
		reqCtx, mayAct = s.resolveTargets(reqCtx, req)
		req, err = s.holdAgentRPC(reqCtx, req, mayAct)
		if errors.As(err, new(heldElsewhere)) {
			if r, ok, herr := s.viaHub(reqCtx, req); ok {
				res, err, done = r, herr, true
			}
		}
	}
	if err == nil && !done {
		res, err = s.dispatchRPC(reqCtx, req)
	}
	looked()
	if s.bgCtx.Err() != nil && c.ctx.Err() == nil {
		_ = c.sendResponse(protocol.NewErrorResponse(req.ID, errSandboxClosed()))
		return
	}
	c.reply(reqCtx, req, res, err)
}

func (c *wsConn) reply(reqCtx context.Context, req protocol.Request, res any, err error) {
	if err != nil {
		if reqCtx.Err() != nil || c.ctx.Err() != nil {
			return
		}
		_ = c.sendResponseContext(reqCtx, protocol.NewErrorResponse(req.ID, unaryRPCError(req, err)))
		return
	}
	if reqCtx.Err() != nil || c.ctx.Err() != nil {
		return
	}
	frame, err := protocol.NewOKResponse(req.ID, res)
	if err != nil {
		_ = c.sendResponseContext(reqCtx, protocol.NewErrorResponse(req.ID, protocol.NewRPCError(protocol.ErrCodeInternal, err.Error(), false)))
		return
	}
	_ = c.sendResponseContext(reqCtx, frame)
}

// onSubscribedContextKey holds the function that an event stream calls once
// it is registered.
type onSubscribedContextKey struct{}

// noteSubscribed lets the client's next request through, if startStream holds
// it back for this stream.
func noteSubscribed(ctx context.Context) {
	if registered, ok := ctx.Value(onSubscribedContextKey{}).(func()); ok {
		registered()
	}
}

func (c *wsConn) startStream(s *Server, req protocol.Request) {
	streamCtx, cancel := context.WithCancel(withAgentThread(withRPCScope(c.ctx, c.scope), c.agentThread))
	stop := context.AfterFunc(s.bgCtx, cancel)
	var win *outputWindow
	if hasOutputWindow(req.Method) {
		win = newOutputWindow(PTYWindowMaxChunks, PTYWindowMaxBytes)
	}
	c.streamsMu.Lock()
	c.streams[req.ID] = &activeStream{cancel: cancel, window: win}
	c.streamsMu.Unlock()

	subscribed := make(chan struct{})
	onSubscribed := sync.OnceFunc(func() { close(subscribed) })
	streamCtx = context.WithValue(streamCtx, onSubscribedContextKey{}, onSubscribed)
	streamCtx, _ = s.withRequestVia(streamCtx, req)
	switch req.Method {
	case protocol.MethodSubscribeEvents, protocol.MethodSubscribeThread, protocol.MethodSubscribeFS:
		// Whatever the client asks next must not miss events after it.
		defer func() { <-subscribed }()
	}

	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer s.calls.Done()
		defer stop()
		defer onSubscribed()
		defer func() {
			c.streamsMu.Lock()
			delete(c.streams, req.ID)
			c.streamsMu.Unlock()
			cancel()
		}()

		err := s.dispatchStream(streamCtx, req, func(item any) error {
			late, _ := item.(lateItem)
			if late.sending != nil {
				item = late.item
			}
			frame, merr := protocol.NewStreamItem(req.ID, item)
			if merr != nil {
				return merr
			}
			if win != nil {
				if aerr := win.acquire(streamCtx, len(frame.Item)); aerr != nil {
					return aerr
				}
			}
			if late.sending != nil {
				if item, ok := late.sending(); ok {
					if frame, merr = protocol.NewStreamItem(req.ID, item); merr != nil {
						return merr
					}
				}
			}
			return c.sendResponseContext(streamCtx, frame)
		})

		if err != nil && !errors.Is(err, context.Canceled) {
			_ = c.sendResponseContext(streamCtx, protocol.NewErrorResponse(req.ID, mapRPCError(err)))
			return
		}
		if streamCtx.Err() == nil {
			_ = c.sendResponseContext(streamCtx, protocol.NewStreamDone(req.ID))
		} else if s.bgCtx.Err() != nil && c.ctx.Err() == nil {
			_ = c.sendResponse(protocol.NewStreamDone(req.ID))
		}
	}()
}

// sendResponse writes a single NDJSON Response frame bound to the connection lifetime.
func (c *wsConn) sendResponse(resp protocol.Response) error {
	return c.sendResponseContext(nil, resp)
}

// sendResponseContext enqueues a single NDJSON Response frame on the connection's
// prioritized writer. Small frames (control, events, errors, small RPC replies)
// jump ahead of queued bulk responses, and frames whose reqCtx is canceled before
// hitting the wire are dropped without consuming socket bandwidth.
func (c *wsConn) sendResponseContext(reqCtx context.Context, resp protocol.Response) error {
	if c.ctx.Err() != nil {
		return c.ctx.Err()
	}
	if reqCtx != nil && reqCtx.Err() != nil {
		return reqCtx.Err()
	}

	payload, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	payload = append(payload, '\n')

	if c.ctx.Err() != nil {
		return c.ctx.Err()
	}
	if reqCtx != nil && reqCtx.Err() != nil {
		return reqCtx.Err()
	}

	item := &wsQueuedWrite{
		ctx:     reqCtx,
		payload: payload,
		done:    make(chan error, 1),
	}
	high := len(payload) <= wsPriorityResponseBytes

	c.writeMu.Lock()
	if c.writeClosed || c.ctx.Err() != nil {
		c.writeMu.Unlock()
		if err := c.ctx.Err(); err != nil {
			return err
		}
		return context.Canceled
	}
	if reqCtx != nil && reqCtx.Err() != nil {
		c.writeMu.Unlock()
		return reqCtx.Err()
	}
	if high {
		c.writeHigh = append(c.writeHigh, item)
	} else {
		c.writeBulk = append(c.writeBulk, item)
	}
	if !c.writeRunning {
		c.writeRunning = true
		c.wg.Add(1)
		go c.runWriter()
	}
	c.writeMu.Unlock()

	var reqDone <-chan struct{}
	if reqCtx != nil {
		reqDone = reqCtx.Done()
	}
	select {
	case err := <-item.done:
		return err
	case <-reqDone:
		c.dropQueuedWrite(item, high)
		return reqCtx.Err()
	case <-c.ctx.Done():
		c.dropQueuedWrite(item, high)
		return c.ctx.Err()
	}
}

func (c *wsConn) dropQueuedWrite(item *wsQueuedWrite, high bool) bool {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	q := &c.writeBulk
	if high {
		q = &c.writeHigh
	}
	idx := slices.Index(*q, item)
	if idx < 0 {
		return false
	}
	*q = slices.Delete(*q, idx, idx+1)
	return true
}

func (c *wsConn) runWriter() {
	defer c.wg.Done()
	highStreak := 0
	for {
		c.writeMu.Lock()
		if c.ctx.Err() != nil {
			err := c.ctx.Err()
			for _, cand := range c.writeHigh {
				cand.done <- err
			}
			for _, cand := range c.writeBulk {
				cand.done <- err
			}
			c.writeHigh = nil
			c.writeBulk = nil
			c.writeRunning = false
			c.writeMu.Unlock()
			return
		}
		popLive := func(q *[]*wsQueuedWrite) *wsQueuedWrite {
			for len(*q) > 0 {
				cand := (*q)[0]
				(*q)[0] = nil
				*q = (*q)[1:]
				if cand.ctx == nil || cand.ctx.Err() == nil {
					return cand
				}
				cand.done <- cand.ctx.Err()
			}
			*q = nil
			return nil
		}

		var item *wsQueuedWrite
		if highStreak >= wsMaxConsecutiveHighWrites && len(c.writeBulk) > 0 {
			item = popLive(&c.writeBulk)
			highStreak = 0
		}
		if item == nil {
			if item = popLive(&c.writeHigh); item != nil {
				if len(c.writeBulk) > 0 {
					highStreak++
				} else {
					highStreak = 0
				}
			} else {
				item = popLive(&c.writeBulk)
				highStreak = 0
			}
		}
		if item == nil {
			c.writeHigh = nil
			c.writeBulk = nil
			c.writeRunning = false
			c.writeMu.Unlock()
			return
		}
		c.writeMu.Unlock()

		var err error
		switch {
		case c.ctx.Err() != nil:
			err = c.ctx.Err()
		case item.ctx != nil && item.ctx.Err() != nil:
			err = item.ctx.Err()
		case c.writeFn != nil:
			err = c.writeFn(c.ctx, item.payload)
		default:
			err = c.writePayload(item.payload)
		}
		item.done <- err
	}
}

// writePayload writes a single complete NDJSON WebSocket message, fragmenting
// large payloads into chunks and closing the connection if no chunk makes
// forward progress within the stall timeout.
func (c *wsConn) writePayload(payload []byte) error {
	stall := c.writeStall
	if stall <= 0 {
		stall = wsWriteStallTimeout
	}
	stalled := time.AfterFunc(stall, c.cancel)
	defer stalled.Stop()

	chunkSize := min(WSFragmentBytes, wsWriteChunkBytes)
	if len(payload) <= chunkSize {
		return c.conn.Write(c.ctx, websocket.MessageText, payload)
	}

	w, err := c.conn.Writer(c.ctx, websocket.MessageText)
	if err != nil {
		return err
	}
	for off := 0; off < len(payload); off += chunkSize {
		end := min(off+chunkSize, len(payload))
		if _, err := w.Write(payload[off:end]); err != nil {
			_ = w.Close()
			return err
		}
		stalled.Reset(stall)
	}
	return w.Close()
}

func extractTerminalID(raw json.RawMessage) string {
	var tmp struct {
		TerminalID string `json:"terminalId"`
	}
	_ = json.Unmarshal(raw, &tmp)
	return tmp.TerminalID
}

func isStreamingMethod(method string) bool {
	switch method {
	case protocol.MethodTerminalAttach,
		protocol.MethodSubscribeEvents,
		protocol.MethodSubscribeThread,
		protocol.MethodSubscribeCommandOutput,
		protocol.MethodSubscribeGit,
		protocol.MethodSubscribeFS:
		return true
	default:
		return false
	}
}

package core

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/singleflight"

	"helico/internal/attachments"
	"helico/internal/daemon"
	"helico/internal/imagegen"
	"helico/internal/mcp"
	"helico/internal/pets"
	"helico/internal/plugins"
	"helico/internal/protocol"
	"helico/internal/sources"
	"helico/internal/store"
)

type Server struct {
	db                      *store.Store
	token                   string
	home                    string
	ctx                     context.Context
	cancel                  context.CancelFunc
	clientsMu               sync.Mutex
	clients                 map[*client]struct{}
	taskWrites              sync.Mutex
	taskOperations          map[string]string
	projectTrustMu          sync.Mutex
	fileWrites              sync.RWMutex
	projectFiles            projectFileCache
	pets                    *pets.Library
	plugins                 *plugins.Registry
	pluginWrites            sync.Mutex
	sources                 *sources.Service
	sourceUpdates           *sources.Updates
	automatic               *sources.AutomaticInvestigations
	sourceBroadcast         sync.Mutex
	sourceWorkers           sync.WaitGroup
	attachments             *attachments.Store
	browser                 browserState
	chatSessions            sync.Map
	wire                    chatWireLog
	wireDone                chan struct{}
	chatLaunching           sync.Map
	sessionImportMu         sync.Mutex
	investigations          sync.Map
	investigationImages     sync.Map
	chatRecoveryMu          sync.Mutex
	chatRecoveryConn        *daemon.Client
	codexCatalogMu          sync.Mutex
	codexCatalog            *chatCatalog
	codexCatalogAccount     string
	claudeCatalogMu         sync.Mutex
	claudeCatalog           *chatCatalog
	claudeCatalogAccount    string
	dshCatalogProblem       atomic.Pointer[chatCatalogProblem]
	environmentMu           sync.Mutex
	agentInstallMu          sync.Mutex
	agentCLI                agentCLIMaintenance
	environment             *environmentView
	worktreeSizes           worktreeSizeCache
	worktreeWrites          sync.Mutex
	worktreeSetups          sync.Map
	worktreeMaintenanceWake chan struct{}
	worktreeMaintenanceDone chan struct{}
	dataHome                string
	daemonMu                sync.Mutex
	daemonClient            *daemon.Client
	daemonReaders           sync.WaitGroup
	schedules               scheduleController
	agentUsage              agentUsageReadings
	usageAutomation         usageAutomationController
	usageScan               usageScanController
	accounts                agentAccountState
	usageLimits             usageLimitController
	awake                   *computerAwake
	mobile                  atomic.Pointer[mobileService]
	profileWrites           sync.Mutex
	squadWrites             sync.Mutex
	squadLifecycle          sync.Mutex
	squadCallWrites         sync.Mutex
	squadWorkerDone         chan struct{}
	channels                atomic.Pointer[channelService]
	credentials             *store.Credentials
	mcpServers              *mcp.Configuration
	skills                  *skillsLibrary
	mcpWrites               sync.Mutex
	todoWrites              sync.Mutex
	commandWrites           sync.Mutex
	chatSettingsMu          sync.Mutex
	promptSuggestionsMu     sync.Mutex
	promptSuggestions       atomic.Bool
	titleSettingsRevision   uint64
	titleRequests           sync.WaitGroup
	modelProviderMu         sync.Mutex
	imageSettingsMu         sync.Mutex
	imageEndpoint           imagegen.Endpoint
	imageBusy               atomic.Bool
	gitInspections          singleflight.Group
	gitStatusRevision       atomic.Uint64
	gitWritesMu             sync.Mutex
	gitWrites               map[string]bool
	gitAgentCheckouts       map[string]int
	quickRequests           chan struct{}
	translations            translations
	formatSuggestions       discussionFormatSuggestions
	discussionWork          discussionWork
	agentDelegation         agentDelegation
	projectStar             *projectStarService
	pullRequestHost         *pullRequestGitHub
	pullRequestRefreshing   singleflight.Group
	pullRequestStarted      atomic.Bool
	pullRequestDiscoveries  sync.Map
	pullRequestWake         chan struct{}
	pullRequestDone         chan struct{}
	terminalAllowances      sync.Map
	portScans               singleflight.Group
}

func NewServer(ctx context.Context, db *store.Store, token, home, dataHome string) *Server {
	ctx, cancel := context.WithCancel(ctx)
	server := &Server{db: db, token: token, home: home, dataHome: dataHome, ctx: ctx, cancel: cancel,
		clients: make(map[*client]struct{}), taskOperations: map[string]string{},
		quickRequests:           make(chan struct{}, 2),
		worktreeMaintenanceWake: make(chan struct{}, 1), worktreeMaintenanceDone: make(chan struct{}),
		pullRequestWake: make(chan struct{}, 1), pullRequestDone: make(chan struct{}),
		agentDelegation: agentDelegation{wake: make(chan struct{}, 1), done: make(chan struct{}), setups: make(map[string]context.CancelFunc)},
		plugins:         plugins.NewRegistry(filepath.Join(dataHome, "plugins"), protocol.AppVersion), attachments: attachments.New(dataHome)}
	credentials := store.NewCredentials(dataHome)
	server.schedules.wake = make(chan struct{}, 1)
	server.wireDone = make(chan struct{})
	server.promptSuggestions.Store(true)
	if settings, _, err := loadChatSettings(filepath.Join(dataHome, "chat-settings.json")); err == nil {
		server.wire.enabled.Store(settings.WireLog)
		server.promptSuggestions.Store(settings.PromptSuggestions)
	}
	server.awake = newComputerAwake(dataHome)
	server.credentials = credentials
	server.mcpServers = mcp.NewConfiguration(dataHome, credentials, func(servers []mcp.Server) {
		server.broadcast("mcpServers.changed", map[string]any{"servers": servers})
	})
	library, err := pets.Open(ctx, filepath.Join(dataHome, "pets"), os.Getenv("HELICO_PET_DIRECTORY"), nil, func(state pets.State) {
		server.broadcast("pets.changed", state)
	})
	if err != nil {
		log.Printf("Open pet library: %v", err)
	}
	server.pets = library
	server.initSkills(ctx)
	server.initAgentCLI()
	if err := sources.MigrateLegacyJira(dataHome, credentials); err != nil {
		log.Printf("Legacy Jira configuration: %v", err)
	}
	if err := db.RecoverPluginToolWrites(ctx); err != nil {
		log.Printf("Recover plugin tool writes: %v", err)
	}
	server.recoverTaskRedos()
	if err := server.recoverSmallModelJobs(ctx); err != nil {
		log.Printf("Recover small-model jobs: %v", err)
	}
	server.plugins.SetSettingsLookup(func(id string) ([]map[string]string, error) { return sources.ConfiguredSettings(dataHome, id) })
	server.sources = sources.New(ctx, dataHome, db, server.plugins, credentials, server.attachments, server.sourcesChanged, func(inbox sources.Inbox) {
		server.broadcast("sources.inboxChanged", map[string]any{"inbox": inbox})
	})
	if repository := protocol.DesktopRepository(); repository != "" {
		server.projectStar = &projectStarService{ctx: ctx, http: providerHTTPClient, sources: server.sources, path: "/user/starred/" + repository}
	}
	server.pullRequestHost = newPullRequestGitHub(server.sources)
	server.sourceUpdates = sources.NewUpdates(ctx, server.sources, db, func(summaries []sources.UpdateSummary) {
		server.broadcast("sources.updatesChanged", map[string]any{"summaries": summaries})
	}, server.taskChanged, server.sendSourceDelivery, server.sourceDeliveryReceipt)
	server.automatic = sources.NewAutomaticInvestigations(ctx, server.sources, db,
		server.validateAutomaticInvestigation, server.launchAutomaticInvestigation, server.observeAutomaticInvestigation,
		func(ref sources.Ref, info sources.AutoInvestigationInfo, run *store.InvestigationRunInfo) {
			notification := map[string]any{"provider": ref.Provider, "instance": ref.Instance, "info": info}
			if run != nil {
				notification["run"] = run
			}
			server.broadcast("sources.autoInvestigationChanged", notification)
		})
	server.sourceWorkers.Go(server.sources.Poll)
	server.sourceWorkers.Go(server.sourceUpdates.Run)
	server.sourceWorkers.Go(server.automatic.Run)
	go server.monitorBrowserHost()
	go server.maintainWorktrees()
	go server.maintainWireLogs()
	go server.watchEnvironment()
	go server.watchAgentCLI()
	go server.maintainIdleChats()
	server.runDiscussionWork(func() error { return server.recoverDiscussions(ctx) })
	server.squadWorkerDone = make(chan struct{})
	go server.runSquads()
	return server
}

func (s *Server) Close() {
	s.cancel()
	if s.pets != nil {
		s.pets.Close()
	}
	<-s.agentCLI.done
	s.chatSessions.Range(func(_, value any) bool {
		stage := value.(*chatSession)
		if stage.chat.agent == "cursor" {
			stage.mu.Lock()
			s.armCursorDeadline(stage)
			stage.mu.Unlock()
		}
		return true
	})
	<-s.wireDone
	<-s.squadWorkerDone
	s.usageAutomation.wait()
	s.usageScan.wait()
	s.daemonMu.Lock()
	if s.daemonClient != nil {
		s.daemonClient.Close()
	}
	s.daemonMu.Unlock()
	s.daemonReaders.Wait()
	s.agentDelegation.wait()
	s.discussionWork.wait()
	s.chatSettingsMu.Lock()
	s.chatSettingsMu.Unlock()
	s.titleRequests.Wait()
	s.accounts.wait()
	s.schedules.wait()
	s.agentUsage.wait()
	if s.awake != nil {
		s.awake.mu.Lock()
		done := s.awake.done
		s.awake.mu.Unlock()
		if done != nil {
			<-done
		}
	}
	if s.worktreeMaintenanceDone != nil {
		<-s.worktreeMaintenanceDone
	}
	if s.pullRequestStarted.Load() {
		<-s.pullRequestDone
	}
	if service := s.channels.Load(); service != nil {
		<-service.done
	}
	s.sourceWorkers.Wait()
	if service := s.mobile.Load(); service != nil {
		service.mu.Lock()
		defer service.mu.Unlock()
		service.stopLocked()
	}
}

func (s *Server) Done() <-chan struct{} { return s.ctx.Done() }

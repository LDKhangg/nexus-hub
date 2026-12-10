package main

import (
	"context"
	"errors"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/adapters/control/telegram"
	githubapi "github.com/LDKhangg/nexus-hub/internal/adapters/github"
	"github.com/LDKhangg/nexus-hub/internal/adapters/llm"
	"github.com/LDKhangg/nexus-hub/internal/adapters/netguard"
	"github.com/LDKhangg/nexus-hub/internal/adapters/sources/clickupchat"
	"github.com/LDKhangg/nexus-hub/internal/adapters/storage"
	"github.com/LDKhangg/nexus-hub/internal/adapters/tools/catalog"
	clickuptools "github.com/LDKhangg/nexus-hub/internal/adapters/tools/clickup"
	codetools "github.com/LDKhangg/nexus-hub/internal/adapters/tools/code"
	"github.com/LDKhangg/nexus-hub/internal/adapters/tools/execrunner"
	githubtools "github.com/LDKhangg/nexus-hub/internal/adapters/tools/github"
	"github.com/LDKhangg/nexus-hub/internal/agent"
	"github.com/LDKhangg/nexus-hub/internal/agent/tools"
	"github.com/LDKhangg/nexus-hub/internal/behavior"
	"github.com/LDKhangg/nexus-hub/internal/behavior/chatpoll"
	httpdelivery "github.com/LDKhangg/nexus-hub/internal/delivery/http"
	"github.com/LDKhangg/nexus-hub/internal/domain"
	"github.com/LDKhangg/nexus-hub/internal/memory"
	"github.com/LDKhangg/nexus-hub/internal/orchestrator"
	"github.com/LDKhangg/nexus-hub/internal/policy"
	"github.com/LDKhangg/nexus-hub/internal/relay"
	"github.com/LDKhangg/nexus-hub/internal/reporting"
	"github.com/LDKhangg/nexus-hub/internal/secrets"
	"github.com/LDKhangg/nexus-hub/internal/settings"
	"github.com/LDKhangg/nexus-hub/internal/tenant"
	"github.com/LDKhangg/nexus-hub/internal/workflow"
	"github.com/jackc/pgx/v5/pgxpool"
)

type agentServices struct {
	orchestrator *agent.Orchestrator
	actions      *relay.ActionWorker
	known        map[string]tenant.Tier
	reg          *tools.Registry
	limits       tools.Limits
	people       *storage.PeopleRepository
	store        *storage.AgentStore
	// policy is the Phase 9 policy engine. P1 constructs it; the tool
	// executor and the orchestrator actions call it from P2/P3.
	policy *policy.Engine
	// policyStore holds rule sets, decisions and policy gates.
	policyStore *storage.PolicyStore
	gitRunner   *execrunner.Runner

	conversations workflow.ConversationStore
	// provider returns the workspace's default LLM provider.
	provider func(ctx context.Context, ws string) (domain.LLMProvider, error)
	// investigators returns the workspace's Tier-2 investigator (nil when
	// the provider has no tool calling).
	investigators func(ctx context.Context, ws string) (agent.Investigator, error)
}

// ensurePrivateDirs creates the managed-clone and git tmp directories 0700.
func ensurePrivateDirs(dirs ...string) error {
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return errors.New("cannot create agent data directory")
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return errors.New("cannot secure agent data directory")
		}
	}
	return nil
}

// resolveGit returns the configured git path, or git from PATH.
func resolveGit(configured string) (string, error) {
	if configured != "" {
		return configured, nil
	}
	p, err := exec.LookPath("git")
	if err != nil {
		return "", err
	}
	return filepath.Abs(p)
}

// buildTools assembles every agent tool plus extra (the engine's own read
// tools, such as memory_search). Code tools are skipped (with a warning)
// when git is unavailable.
func buildTools(s settings.Settings, resolver *secrets.Resolver, redactor *agent.Redactor, extra ...tools.Tool) (*tools.Registry, error) {
	return buildToolsWithPeople(s, resolver, redactor, nil, extra...)
}

func buildToolsWithPeople(s settings.Settings, resolver *secrets.Resolver, redactor *agent.Redactor, directory *storage.PeopleRepository, extra ...tools.Tool) (*tools.Registry, error) {
	reg, _, err := buildToolRegistry(s, resolver, redactor, directory, extra...)
	return reg, err
}

func buildToolRegistry(s settings.Settings, resolver *secrets.Resolver, redactor *agent.Redactor, directory *storage.PeopleRepository, extra ...tools.Tool) (*tools.Registry, *execrunner.Runner, error) {
	apiClient := netguard.Client(s.ToolTimeout, netguard.DefaultHosts)
	creds := githubapi.NewCredentials(apiClient, resolver, redactor, nil)
	gh := githubapi.NewClient(apiClient, creds)
	all := append([]tools.Tool{}, githubtools.NewReadTools(gh, directory)...)
	all = append(all, githubtools.NewWriteTools(gh, redactor, directory)...)
	all = append(all, githubtools.NewDangerousTools(gh, redactor, directory)...)
	all = append(all, clickuptools.NewTaskTool(apiClient, resolver))
	all = append(all, clickuptools.NewAssistantReadTaskTool(apiClient, resolver, clickupchat.New(apiClient)))
	// ClickUp writes of the behavior action library: tier write, not repo
	// scoped, so agent jobs can never call them (no repo grant allows them).
	all = append(all, clickuptools.NewWriteTools(apiClient, resolver)...)
	// Run-level actions of the behavior engine (approve a pull request as
	// the owner's pat account, react to a ClickUp Chat message). They are
	// ActionOnly: offered and run only by the behavior action executor.
	all = append(all, githubtools.NewApproveTool(gh, directory))
	// Read of a pull request's change for the AI review comment (ActionOnly).
	all = append(all, githubtools.NewDiffTool(gh))
	all = append(all, clickuptools.NewChatReactionTool(apiClient, resolver, clickupchat.New(apiClient)))
	// Undo of a run-level reaction (/undo), also ActionOnly.
	all = append(all, clickuptools.NewChatReactionRemoveTool(apiClient, resolver, clickupchat.New(apiClient)))
	all = append(all, extra...)
	var runner *execrunner.Runner
	gitPath, gitErr := resolveGit(s.GitPath)
	if s.GitSandbox {
		if gitErr == nil {
			runner, gitErr = execrunner.NewSandboxed(gitPath, s.TmpDir, execrunner.SandboxConfig{BwrapPath: s.BwrapPath})
		}
		if gitErr != nil {
			log.Print("git sandbox: unavailable; git calls fail closed with sandbox_unavailable")
			runner = execrunner.NewUnavailable("sandbox_unavailable")
		} else {
			log.Print("git sandbox: ready")
		}
	} else {
		log.Print("WARNING: git_sandbox=false; use only on a non-production development box")
		if gitErr == nil {
			runner, gitErr = execrunner.New(gitPath, s.TmpDir)
		}
		if gitErr != nil {
			log.Print("git runner: unavailable; git calls fail closed with git_unavailable")
			runner = execrunner.NewUnavailable("git_unavailable")
		}
	}
	all = append(all, codetools.NewReadTools(runner, s.ReposDir)...)
	all = append(all, codetools.NewWorkspaceTools(runner, creds, s.ReposDir, s.MaxCloneBytes, redactor)...)
	reg, err := tools.NewRegistry(all...)
	if err != nil {
		_ = runner.Close()
		return nil, nil, err
	}
	return reg, runner, nil
}

func buildAgent(pool *pgxpool.Pool, s settings.Settings, resolver *secrets.Resolver, redactor *agent.Redactor, sender *telegram.Client, ops opsServices, extra ...tools.Tool) (agentServices, error) {
	directory, err := storage.NewPeopleRepository(pool)
	if err != nil {
		return agentServices{}, errors.New("people directory startup failed")
	}
	reg, gitRunner, err := buildToolRegistry(s, resolver, redactor, directory, extra...)
	if err != nil {
		return agentServices{}, errors.New("tool registry startup failed")
	}
	built := false
	defer func() {
		if !built {
			_ = gitRunner.Close()
		}
	}()
	store, err := storage.NewAgentStore(pool)
	if err != nil {
		return agentServices{}, errors.New("agent store startup failed")
	}
	known := reg.Tiers()
	store.SetKnownTools(known)
	runs, err := storage.NewToolRunStore(pool)
	if err != nil {
		return agentServices{}, errors.New("tool run store startup failed")
	}
	actions, err := storage.NewActionStore(pool)
	if err != nil {
		return agentServices{}, errors.New("action store startup failed")
	}
	conversations, err := storage.NewConversationStore(pool)
	if err != nil {
		return agentServices{}, errors.New("conversation store startup failed")
	}
	llmHTTP := netguard.Client(0, netguard.DefaultHosts) // the SDK applies its own request timeouts
	// The provider comes from llm_provider: the Anthropic API (key from the
	// workspace credential) or a CLI signed in on the host. Only the
	// provider name is logged, never a credential or a path.
	factory, err := llm.NewFactory(s, resolver, llmHTTP, s.TmpDir)
	if err != nil {
		return agentServices{}, errors.New("llm provider startup failed")
	}
	// Every model call is counted in the spend ledger and checked against
	// llm_daily_budget_usd (Phase 12).
	factory.SetMeter(ops.meter)
	log.Printf("llm provider: %s", factory.Provider())
	if !factory.Ready() {
		log.Printf("llm provider %s: binary not usable; LLM work falls back to notices (llm_unconfigured)", factory.Provider())
	}
	client := factory.Client
	models := func(ctx context.Context, ws string) (agent.Triager, agent.Investigator, error) {
		c, err := client(ctx, ws)
		if err != nil {
			return nil, nil, err
		}
		var inv agent.Investigator
		if tc := c.ToolCalling(); tc != nil {
			inv = agent.NewTier2Actor(tc, s.ActorModel)
		}
		// Tier-1 triage goes through orchestrator Classify (REQ-12); a
		// provider without structured output keeps the plain text prompt.
		var tr agent.Triager = agent.NewTier1Router(c.Default(), s.TriageModel)
		if rt, err := llm.RuntimeFor(c.Default()); err == nil {
			tr = agent.NewClassifyTier1Router(rt, s.TriageModel)
		}
		return tr, inv, nil
	}
	investigators := func(ctx context.Context, ws string) (agent.Investigator, error) {
		_, inv, err := models(ctx, ws)
		return inv, err
	}
	provider := func(ctx context.Context, ws string) (domain.LLMProvider, error) {
		c, err := client(ctx, ws)
		if err != nil {
			return nil, err
		}
		return c.Default(), nil
	}
	compressor := memory.NewCompressor(store, provider, s.SummaryModel, func(v string) string { return redactor.RedactSecrets(agent.CleanInput(v)) })
	limits := tools.DefaultLimits()
	limits.ReadTimeout, limits.NetworkTimeout = s.ToolTimeout, s.GitNetworkTimeout
	policyStore, err := storage.NewPolicyStore(pool)
	if err != nil {
		return agentServices{}, errors.New("policy store startup failed")
	}
	policyEngine := policy.NewEngine(policyStore, policyKnownActions(reg))
	orch := agent.NewOrchestrator(store, models, reg, runs, redactor, compressor, agent.OrchestratorSettings{
		PollInterval: s.AgentPollInterval, Limits: limits,
		MaxInputTokens: s.MaxInputTokens, MaxOutputTokens: s.MaxOutputTokens,
		Policy: policyEngine,
	})
	worker := relay.NewActionWorker(meteredActionStore{ActionStore: actions, hub: ops.hub}, sender, relay.WorkerSettings{PollInterval: s.NoticePollInterval, RequestTimeout: s.NoticeRequestTimeout}, conversations)
	built = true
	return agentServices{orchestrator: orch, actions: worker, known: known, reg: reg, limits: limits, provider: provider, investigators: investigators, people: directory, store: store, conversations: conversations, policy: policyEngine, policyStore: policyStore, gitRunner: gitRunner}, nil
}

// policyKnownActions is the closed set of names a rule set may use: the
// shared catalog (the same set nh policy validates against) plus every
// name of the live registry, so a registered tool is never unknown.
func policyKnownActions(reg *tools.Registry) policy.KnownActions {
	names := make([]string, 0, len(reg.Tiers()))
	for name := range reg.Tiers() {
		names = append(names, name)
	}
	return catalog.PolicyKnownActions(names...)
}

// buildBehaviorEngine wires the behavior run executor and the action
// library: the shared tool registry and LLM client, one tool-run audit
// scoped to behavior runs (reads and action writes), the workspace's
// ClickUp source agent config as the run's grants and credential, and the
// owner's Telegram chat, decision memory and the digest queue. The action
// engine is the run worker's dispatcher and failure notifier, the inbox's
// callback handler and undoer, and a service worker of its own (the
// approval expiry sweep and digest batches).
func buildBehaviorEngine(pool *pgxpool.Pool, s settings.Settings, store *storage.BehaviorStore, integrations *storage.IntegrationRepository, ag agentServices, redactor *agent.Redactor, resolver *secrets.Resolver, messenger behavior.Messenger) (*behavior.RunWorker, *behavior.Engine, error) {
	audit, err := storage.NewBehaviorToolRunStore(pool)
	if err != nil {
		return nil, nil, errors.New("behavior tool run store startup failed")
	}
	policies := behaviorPolicies{integrations: integrations, known: ag.known}
	engine, err := behavior.NewEngine(behavior.ActionDeps{
		Store: store, Defs: store, Profiles: store, Policies: policies,
		Tasks:     taskReader{r: clickuptools.NewTaskReader(netguard.Client(s.ToolTimeout, netguard.DefaultHosts), resolver)},
		Chats:     ownerChats{integrations: integrations, ownerChatID: s.OwnerTelegramChatID},
		Messenger: messenger,
		Callers:   behavior.ActionExecutorFactory(ag.reg, audit, redactor, ag.limits, ag.policy),
		Decisions: behavior.MemoryRecorder{Store: store},
		Digests:   store,
		Redactor:  redactor,
		Reports:   reporting.NewRenderer(reporting.NewPostgresStore(pool), ag.people),
		People:    ag.people,

		Conversations: ag.conversations,
	}, behavior.ActionSettings{OwnerClickUpUserID: s.OwnerClickUpUserID, RequestTimeout: s.NoticeRequestTimeout})
	if err != nil {
		return nil, nil, errors.New("behavior action engine startup failed")
	}
	clickUpAPI := clickupchat.New(netguard.Client(s.ToolTimeout, netguard.DefaultHosts))
	runs := behavior.NewRunWorker(behavior.RunWorkerDeps{
		Runs: store, Defs: store, Profiles: store,
		Policies:       policies,
		Models:         ag.provider,
		Callers:        behavior.ExecutorFactory(ag.reg, audit, redactor, ag.limits),
		Dispatcher:     engine,
		Notifier:       engine,
		Redactor:       redactor,
		ChatMessages:   &chatpoll.MessageReader{Chat: clickUpAPI, Secrets: resolver},
		Comments:       &chatpoll.CommentReader{API: clickUpAPI, Secrets: resolver, People: ag.people},
		Members:        &chatpoll.MemberDirectory{API: clickUpAPI, Secrets: resolver, People: ag.people},
		ChannelMembers: &chatpoll.ChannelMemberDirectory{API: clickUpAPI, Secrets: resolver, People: ag.people},
		People:         ag.people,
	}, behavior.RunWorkerSettings{
		Workers: int(s.BehaviorWorkers), PollInterval: s.BehaviorPollInterval,
		DefaultModel: s.ActorModel, DefaultMaxTokens: int(s.BehaviorMaxTokens), MaxOutputTokens: int(s.MaxOutputTokens),
		ModelFits: func(m string) bool { return settings.ModelFitsProvider(s.LLMProvider, m) },
	})
	return runs, engine, nil
}

// buildClickUpDrafts wires the ClickUp draft-and-confirm flow (Phase 10
// REQ-7): drafts and their audit rows in PostgreSQL, the approval store for
// the preview buttons, the workspace's ClickUp source credential and policy,
// and the task link shown after posting. Nothing posts without "Đăng".
func buildClickUpDrafts(pool *pgxpool.Pool, s settings.Settings, approvals behavior.ApprovalStore, integrations *storage.IntegrationRepository, ag agentServices, redactor *agent.Redactor, resolver *secrets.Resolver, messenger behavior.Messenger) (*behavior.ClickUpDrafts, error) {
	store, err := storage.NewClickUpDraftStore(pool)
	if err != nil {
		return nil, errors.New("clickup draft store startup failed")
	}
	audit, err := storage.NewClickUpDraftToolRunStore(pool)
	if err != nil {
		return nil, errors.New("clickup draft tool run store startup failed")
	}
	policies := behaviorPolicies{integrations: integrations, known: ag.known}
	reader := clickuptools.NewTaskReader(netguard.Client(s.ToolTimeout, netguard.DefaultHosts), resolver)
	drafts, err := behavior.NewClickUpDrafts(behavior.ClickUpDraftDeps{
		Store: store, Approvals: approvals, Messenger: messenger, Policies: policies,
		Callers: behavior.DraftExecutorFactory(ag.reg, audit, redactor, ag.limits, ag.policy),
		People:  ag.people, Redactor: redactor,
		TaskURL: func(ctx context.Context, workspaceID, taskID string) string {
			cfg, err := policies.RunPolicy(ctx, workspaceID, "")
			if err != nil {
				return ""
			}
			st, err := reader.ReadTask(ctx, workspaceID, cfg.ClickUpTokenRef, taskID)
			if err != nil {
				return ""
			}
			return st.URL
		},
	}, behavior.ClickUpDraftSettings{
		Expiry: time.Duration(s.ClickUpDraftExpiryHours) * time.Hour, RequestTimeout: s.NoticeRequestTimeout,
	})
	if err != nil {
		return nil, errors.New("clickup drafts startup failed")
	}
	return drafts, nil
}

// taskReader adapts the ClickUp exact task reader to the engine.
type taskReader struct{ r *clickuptools.TaskReader }

func (t taskReader) ReadTask(ctx context.Context, workspaceID, tokenRef, taskID string) (behavior.TaskState, error) {
	st, err := t.r.ReadTask(ctx, workspaceID, tokenRef, taskID)
	if err != nil {
		return behavior.TaskState{}, err
	}
	return behavior.TaskState{ID: st.ID, Name: st.Name, Status: st.Status, StatusType: st.StatusType, AssigneeIDs: st.AssigneeIDs, Description: st.Description, Markdown: st.Markdown}, nil
}

// ownerChats reaches the owner: through the bot and chat a Telegram command
// came from, otherwise through the workspace's first enabled Telegram
// control integration and the owner_telegram_chat_id setting.
type ownerChats struct {
	integrations *storage.IntegrationRepository
	ownerChatID  int64
}

func telegramControl(in tenant.Integration) bool {
	return in.IsEnabled && in.Platform == "telegram" && (in.Role == tenant.IntegrationRoleControl || in.Role == tenant.IntegrationRoleBoth)
}

func (o ownerChats) OwnerChat(ctx context.Context, workspaceID string, t behavior.TriggerData) (behavior.ChatRef, error) {
	if t.TelegramChatID != 0 && t.IntegrationID != "" {
		if in, err := o.integrations.Get(ctx, workspaceID, t.IntegrationID); err == nil && telegramControl(in) {
			return behavior.ChatRef{WorkspaceID: workspaceID, IntegrationID: in.ID, ChatID: t.TelegramChatID, ThreadID: t.TelegramThreadID}, nil
		}
	}
	list, err := o.integrations.List(ctx, workspaceID, 100, 0)
	if err != nil {
		return behavior.ChatRef{}, err
	}
	// The workspace's own group wins; owner_telegram_chat_id is the fallback.
	for _, in := range list {
		if telegramControl(in) {
			if chat := tenant.TelegramOwnerChatID(in.Config); chat != 0 {
				return behavior.ChatRef{WorkspaceID: workspaceID, IntegrationID: in.ID, ChatID: chat}, nil
			}
		}
	}
	if o.ownerChatID == 0 {
		return behavior.ChatRef{}, errors.New("owner_telegram_chat_id is not set")
	}
	for _, in := range list {
		if telegramControl(in) {
			return behavior.ChatRef{WorkspaceID: workspaceID, IntegrationID: in.ID, ChatID: o.ownerChatID}, nil
		}
	}
	return behavior.ChatRef{}, errors.New("no Telegram control integration in workspace")
}

// buildTopicRouter wires the Telegram topic router: the topic store, the bot
// for forum calls, the ClickUp task title, custom id and URL for topic names
// and the pinned task link, and the execution's resource bindings. The task
// is read only to name a topic and build its link; nothing is stored.
func buildTopicRouter(pool *pgxpool.Pool, s settings.Settings, integrations *storage.IntegrationRepository, ag agentServices, resolver *secrets.Resolver, messenger behavior.TopicClient) (*behavior.TopicRouter, error) {
	store, err := storage.NewTelegramTopicStore(pool)
	if err != nil {
		return nil, errors.New("telegram topic store startup failed")
	}
	policies := behaviorPolicies{integrations: integrations, known: ag.known}
	reader := clickuptools.NewTaskReader(netguard.Client(s.ToolTimeout, netguard.DefaultHosts), resolver)
	deps := behavior.TopicRouterDeps{
		Store: store, Client: messenger,
		TaskInfo: func(ctx context.Context, workspaceID, integrationID, taskID string) (behavior.TaskTopicInfo, error) {
			cfg, err := policies.RunPolicy(ctx, workspaceID, integrationID)
			if err != nil {
				return behavior.TaskTopicInfo{}, err
			}
			st, err := reader.ReadTask(ctx, workspaceID, cfg.ClickUpTokenRef, taskID)
			return behavior.TaskTopicInfo{Title: st.Name, CustomID: st.CustomID, URL: st.URL}, err
		},
		// A custom task ID (FC-6583) is read with the team of the task URL or,
		// without one, of the workspace's ClickUp source; both must agree.
		ResolveTask: func(ctx context.Context, workspaceID string, ref behavior.TaskRef) (string, error) {
			cfg, err := policies.RunPolicy(ctx, workspaceID, "")
			if err != nil {
				return "", err
			}
			team := ref.TeamID
			if team == "" {
				team = cfg.ClickUpTeamID
			} else if cfg.ClickUpTeamID != "" && cfg.ClickUpTeamID != team {
				return "", errors.New("task team does not match the workspace")
			}
			if team == "" {
				return "", errors.New("no ClickUp team for custom task ID")
			}
			return reader.ResolveCustomID(ctx, workspaceID, cfg.ClickUpTokenRef, ref.ID, team)
		},
	}
	if lister, ok := ag.conversations.(workflow.ResourceLister); ok {
		deps.Resources = lister
	}
	return behavior.NewTopicRouter(deps)
}

// buildTopicLifecycle wires the topic lifecycle: it closes the topic of a
// done/closed ClickUp task once no execution of the task is active. Task
// status is read only to learn whether the task is done.
func buildTopicLifecycle(pool *pgxpool.Pool, s settings.Settings, integrations *storage.IntegrationRepository, ag agentServices, resolver *secrets.Resolver, closer behavior.TopicCloser, reader workflow.Reader, workspaces *storage.WorkspaceRepository) (*behavior.TopicLifecycle, error) {
	store, err := storage.NewTelegramTopicStore(pool)
	if err != nil {
		return nil, errors.New("telegram topic store startup failed")
	}
	policies := behaviorPolicies{integrations: integrations, known: ag.known}
	tasks := clickuptools.NewTaskReader(netguard.Client(s.ToolTimeout, netguard.DefaultHosts), resolver)
	return behavior.NewTopicLifecycle(behavior.TopicLifecycleDeps{
		Store: store, Closer: closer, Executions: ag.conversations, Reader: reader,
		CloseStatuses: s.TopicCloseStatuses,
		LinkRetention: time.Duration(s.MessageLinkRetentionDays) * 24 * time.Hour,
		Workspaces: func(ctx context.Context) ([]string, error) {
			var ids []string
			for offset := int32(0); ; offset += 100 {
				page, err := workspaces.List(ctx, 100, offset)
				if err != nil {
					return nil, err
				}
				for _, w := range page {
					ids = append(ids, w.ID)
				}
				if len(page) < 100 {
					return ids, nil
				}
			}
		},
		ReadTask: func(ctx context.Context, workspaceID, taskID string) (string, string, error) {
			cfg, err := policies.RunPolicy(ctx, workspaceID, "")
			if err != nil {
				return "", "", err
			}
			st, err := tasks.ReadTask(ctx, workspaceID, cfg.ClickUpTokenRef, taskID)
			return st.Status, st.StatusType, err
		},
	})
}

// behaviorPolicies finds a run's grants: the agent config of the ClickUp
// source the trigger came through, or, for a trigger from another
// integration (a Telegram command), the workspace's first enabled ClickUp
// source.
type behaviorPolicies struct {
	integrations *storage.IntegrationRepository
	known        map[string]tenant.Tier
}

func clickUpSource(in tenant.Integration) bool {
	return in.IsEnabled && in.Platform == "clickup" && (in.Role == tenant.IntegrationRoleSource || in.Role == tenant.IntegrationRoleBoth)
}

func (p behaviorPolicies) RunPolicy(ctx context.Context, workspaceID, integrationID string) (tenant.AgentConfig, error) {
	if integrationID != "" {
		in, err := p.integrations.Get(ctx, workspaceID, integrationID)
		if err == nil && clickUpSource(in) {
			return tenant.ParseAgentConfig(in.Config, p.known)
		}
	}
	list, err := p.integrations.List(ctx, workspaceID, 100, 0)
	if err != nil {
		return tenant.AgentConfig{}, err
	}
	for _, in := range list {
		if clickUpSource(in) {
			return tenant.ParseAgentConfig(in.Config, p.known)
		}
	}
	return tenant.AgentConfig{}, errors.New("no ClickUp source in workspace")
}

// buildChatPoller wires the ClickUp Chat poller: every enabled ClickUp
// source with a team ID, its agent config's ClickUp token reference, the
// behavior store for enabled versions, the poll state and the chat run
// starter, and the owner's Telegram chat for the unauthorized notice.
func buildChatPoller(s settings.Settings, store *storage.BehaviorStore, workspaces *storage.WorkspaceRepository, integrations *storage.IntegrationRepository, known map[string]tenant.Tier, resolver *secrets.Resolver, messenger behavior.Messenger) *chatpoll.Poller {
	return chatpoll.New(chatpoll.Deps{
		Targets:   chatPollTargets{workspaces: workspaces, integrations: integrations, known: known},
		Versions:  store,
		State:     store,
		Runs:      store,
		Chat:      clickupchat.New(netguard.Client(s.ToolTimeout, netguard.DefaultHosts)),
		Secrets:   resolver,
		Chats:     ownerChats{integrations: integrations, ownerChatID: s.OwnerTelegramChatID},
		Messenger: messenger,
		Profiles:  store,
	}, chatpoll.Settings{Interval: s.ClickUpChatPollInterval, OwnerClickUpUserID: s.OwnerClickUpUserID})
}

// chatPollTargets lists, across all workspaces, the enabled ClickUp
// sources that have a clickup_team_id and a valid agent config; the token
// reference is the agent config's clickup_token_ref (default "clickup"),
// the same one the ClickUp tools resolve.
type chatPollTargets struct {
	workspaces   *storage.WorkspaceRepository
	integrations *storage.IntegrationRepository
	known        map[string]tenant.Tier
}

// chatPollPage is the page size of the workspace and integration listings.
const chatPollPage = 100

func (c chatPollTargets) ChatPollTargets(ctx context.Context) ([]chatpoll.Target, error) {
	var out []chatpoll.Target
	for off := int32(0); ; off += chatPollPage {
		wss, err := c.workspaces.List(ctx, chatPollPage, off)
		if err != nil {
			return nil, err
		}
		for _, ws := range wss {
			targets, err := c.workspaceTargets(ctx, ws.ID)
			if err != nil {
				return nil, err
			}
			out = append(out, targets...)
		}
		if len(wss) < chatPollPage {
			return out, nil
		}
	}
}

func (c chatPollTargets) workspaceTargets(ctx context.Context, workspaceID string) ([]chatpoll.Target, error) {
	var out []chatpoll.Target
	for off := int32(0); ; off += chatPollPage {
		list, err := c.integrations.List(ctx, workspaceID, chatPollPage, off)
		if err != nil {
			return nil, err
		}
		for _, in := range list {
			if !clickUpSource(in) {
				continue
			}
			team, _ := in.Config["clickup_team_id"].(string)
			team = strings.TrimSpace(team)
			if team == "" {
				continue
			}
			cfg, err := tenant.ParseAgentConfig(in.Config, c.known)
			if err != nil {
				log.Printf("clickup chat poll: invalid agent config workspace=%s integration=%s", workspaceID, in.ID)
				continue
			}
			out = append(out, chatpoll.Target{WorkspaceID: workspaceID, IntegrationID: in.ID, TeamID: team, TokenRef: cfg.ClickUpTokenRef})
		}
		if len(list) < chatPollPage {
			return out, nil
		}
	}
}

// telegramPollTimeout is the HTTP timeout of getUpdates calls: longer than
// the long-poll wait so an idle poll is never cut off.
const telegramPollTimeout = telegram.DefaultPollTimeout + 20*time.Second

// buildTelegramPoller wires Telegram long polling: every enabled Telegram
// control integration, the bot token reference the messenger uses, a
// Telegram client allowed only the API hosts, and the webhook's handler.
func buildTelegramPoller(workspaces *storage.WorkspaceRepository, integrations *storage.IntegrationRepository, resolver *secrets.Resolver, handler *httpdelivery.TelegramHandler) *telegram.Poller {
	api := telegram.NewClient(netguard.Client(telegramPollTimeout, netguard.DefaultHosts), resolver)
	return telegram.NewPoller(telegramPollTargets{workspaces: workspaces, integrations: integrations}, api, handler, telegram.PollerSettings{})
}

// telegramPollTargets lists, across all workspaces, the enabled Telegram
// control integrations with a valid bot token reference (the same check
// as telegram.ControlTokenRef).
type telegramPollTargets struct {
	workspaces   *storage.WorkspaceRepository
	integrations *storage.IntegrationRepository
}

func (c telegramPollTargets) TelegramPollTargets(ctx context.Context) ([]telegram.PollTarget, error) {
	var out []telegram.PollTarget
	for off := int32(0); ; off += chatPollPage {
		wss, err := c.workspaces.List(ctx, chatPollPage, off)
		if err != nil {
			return nil, err
		}
		for _, ws := range wss {
			for ioff := int32(0); ; ioff += chatPollPage {
				list, err := c.integrations.List(ctx, ws.ID, chatPollPage, ioff)
				if err != nil {
					return nil, err
				}
				for _, in := range list {
					if !telegramControl(in) {
						continue
					}
					cfg, err := tenant.ParseTelegramTargetConfig(tenant.OwnerTargetConfig(in.Config))
					if err != nil {
						continue
					}
					out = append(out, telegram.PollTarget{WorkspaceID: ws.ID, IntegrationID: in.ID, TokenRef: cfg.BotTokenRef})
				}
				if len(list) < chatPollPage {
					break
				}
			}
		}
		if len(wss) < chatPollPage {
			return out, nil
		}
	}
}

// --- durable workflow runtime ---

// Durable workflow runtime tuning: how often the reconciler runs, and how
// many runs, batches and orphan batches one starter pass handles per
// cut-over workspace.
const (
	workflowReconcileInterval = 30 * time.Second
	workflowStartBatch        = 20
)

// workflowRuntime is the durable workflow runtime of the server: the
// generic job worker, the startup and periodic reconciler, and the starter
// of cut-over workspaces (behavior runs created by the existing trigger
// paths, due agent batches through StartDueBatches, and the release of
// agent batches whose execution failed or was cancelled). The starters
// create nothing for a workspace still in legacy runtime mode, whose work
// the legacy claimers keep taking.
type workflowRuntime struct {
	store      *storage.WorkflowStore
	commands   workflow.Engine
	agents     *storage.AgentWorkflowStore
	worker     *workflow.Worker
	reconciler *workflow.Reconciler
	orch       *agent.Orchestrator
	pipeline   agent.PipelineSettings
	interval   time.Duration
	// queueMaxPending is queue_max_pending (Phase 12 REQ-7): at or above it
	// the starter defers new non-urgent executions. backpressured is the
	// current state, used only by the starter goroutine to log changes.
	queueMaxPending int64
	backpressured   bool
}

// buildWorkflowRuntime registers the behavior and agent step executors
// (behavior approvals become durable waits) and builds the runtime.
func buildWorkflowRuntime(pool *pgxpool.Pool, s settings.Settings, ag agentServices, behaviors *storage.BehaviorStore, runs *behavior.RunWorker, engine *behavior.Engine, onStepFailure func(workflow.ReasonCode, bool), extra func(*workflow.Registry, *storage.WorkflowStore) error) (*workflowRuntime, error) {
	store, err := storage.NewWorkflowStore(pool)
	if err != nil {
		return nil, errors.New("workflow store startup failed")
	}
	agents, err := storage.NewAgentWorkflowStore(ag.store, store)
	if err != nil {
		return nil, errors.New("agent workflow store startup failed")
	}
	reg := workflow.NewRegistry()
	behaviorSteps, err := behavior.NewWorkflowSteps(runs, behaviors, store, ag.conversations)
	if err != nil {
		return nil, errors.New("behavior workflow steps startup failed")
	}
	if err := behaviorSteps.EnableApprovalWaits(behaviors, engine); err != nil {
		return nil, errors.New("behavior approval waits startup failed")
	}
	if err := behaviorSteps.Register(reg); err != nil {
		return nil, errors.New("behavior workflow steps registration failed")
	}
	agentSteps, err := agent.NewWorkflowSteps(ag.orchestrator, agents, store, ag.conversations)
	if err != nil {
		return nil, errors.New("agent workflow steps startup failed")
	}
	if err := agentSteps.Register(reg); err != nil {
		return nil, errors.New("agent workflow steps registration failed")
	}
	if extra != nil {
		if err := extra(reg, store); err != nil {
			return nil, errors.New("local task step startup failed")
		}
	}
	// The behavior run executors plus one for the comment pipeline, which
	// the legacy agent worker ran on its own.
	// The per-workspace concurrency cap (Phase 12 REQ-7) is enforced at
	// claim time; resumes and the owner's executions are exempt.
	store.SetWorkspaceMaxConcurrent(int(s.WorkspaceMaxConcurrent))
	worker := workflow.NewWorker(store, reg, nil, workflow.WorkerSettings{
		Workers: int(s.BehaviorWorkers) + 1, PollInterval: s.BehaviorPollInterval,
		OnStepFailure: onStepFailure,
	})
	return &workflowRuntime{
		store: store, commands: workflow.NewEngine(store), agents: agents, worker: worker, reconciler: workflow.NewReconciler(store), orch: ag.orchestrator,
		pipeline: agent.PipelineSettings{
			Limits:         ag.limits,
			MaxInputTokens: s.MaxInputTokens, MaxOutputTokens: s.MaxOutputTokens,
			DebounceWindow: s.DebounceWindow, DebounceMaxWait: s.DebounceMaxWait,
		},
		interval:        s.BehaviorPollInterval,
		queueMaxPending: s.QueueMaxPending,
	}, nil
}

// Run reconciles once, then runs the worker, the starter and the periodic
// reconciler until ctx ends (no drain: see RunDrain).
func (r *workflowRuntime) Run(ctx context.Context) error { return r.RunDrain(ctx, ctx) }

// RunDrain reconciles once, then runs the worker, the starter and the
// periodic reconciler until stop ends. On shutdown it stops claiming and
// starting at once, while job steps already in flight keep running until
// they return or hard ends. A step cut off by hard writes nothing more and
// releases its own lease, so the next start's reconciliation resumes it at
// once.
func (r *workflowRuntime) RunDrain(stop, hard context.Context) error {
	r.reconcile(stop)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = r.worker.RunUntil(stop, hard)
	}()
	start := time.NewTicker(r.interval)
	defer start.Stop()
	reconcile := time.NewTicker(workflowReconcileInterval)
	defer reconcile.Stop()
	for {
		select {
		case <-stop.Done():
			<-done
			return nil
		case <-start.C:
			r.startCutOver(stop)
		case <-reconcile.C:
			r.reconcile(stop)
		}
	}
}

// Recover runs the startup reconciliation pass (expired leases back to the
// queue, missing wakeups re-armed, lost signals repaired) before the hub
// serves; Run repeats it, which is idempotent.
func (r *workflowRuntime) Recover(ctx context.Context) error {
	return r.reconciler.Reconcile(ctx, time.Now())
}

// reconcile repairs expired leases, missing wakeups and lost signals. Only
// a category is logged, never record contents.
func (r *workflowRuntime) reconcile(ctx context.Context) {
	if err := r.reconciler.Reconcile(ctx, time.Now()); err != nil && ctx.Err() == nil {
		log.Print("workflow reconciler: some records were not repaired; retried on the next pass")
	}
}

// startCutOver runs one starter pass over the cut-over workspaces.
func (r *workflowRuntime) startCutOver(ctx context.Context) {
	workspaces, err := r.store.WorkflowWorkspaces(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Print("workflow starter: cut-over workspaces not listed")
		}
		return
	}
	headroom := r.startHeadroom(ctx)
	for _, ws := range workspaces {
		if ctx.Err() != nil {
			return
		}
		now := time.Now()
		if headroom <= 0 {
			// Backpressure: only the owner's Telegram commands start. Every
			// other run and agent batch stays stored and pending (its
			// webhook was already answered) until the queue drains.
			if _, err := r.store.StartPendingUrgentBehaviorRuns(ctx, ws, now, workflowStartBatch); err != nil && ctx.Err() == nil {
				log.Printf("workflow starter: workspace %s owner command runs not started", ws)
			}
		} else {
			limit := min(workflowStartBatch, headroom)
			n, err := r.store.StartPendingBehaviorRuns(ctx, ws, now, limit)
			if err != nil && ctx.Err() == nil {
				log.Printf("workflow starter: workspace %s behavior runs not started", ws)
			}
			headroom -= n
			if headroom > 0 {
				m, err := r.agents.StartDueBatches(ctx, ws, now, r.pipeline, min(workflowStartBatch, headroom))
				if err != nil && ctx.Err() == nil {
					log.Printf("workflow starter: workspace %s agent batches not started", ws)
				}
				headroom -= m
			}
		}
		if _, err := r.orch.ReleaseOrphanBatches(ctx, r.agents, ws, workflowStartBatch); err != nil && ctx.Err() == nil {
			log.Printf("workflow starter: workspace %s orphan agent batches not released", ws)
		}
	}
}

// startHeadroom returns how many new non-urgent executions this starter
// pass may create: queue_max_pending minus the jobs waiting for a claim
// hub-wide, or 0 under backpressure (Phase 12 REQ-7). It logs each change
// of the backpressure state with counts only. A failed count does not
// block starts (the hub behaves as before the cap existed).
func (r *workflowRuntime) startHeadroom(ctx context.Context) int {
	if r.queueMaxPending <= 0 {
		return math.MaxInt32
	}
	pending, err := r.store.CountPendingWork(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Print("workflow starter: queued job count unavailable; starting without backpressure")
		}
		return workflowStartBatch
	}
	over := pending >= r.queueMaxPending
	if over != r.backpressured {
		r.backpressured = over
		if over {
			log.Printf("workflow starter: backpressure on: %d queued jobs, queue_max_pending %d; new non-urgent executions deferred", pending, r.queueMaxPending)
		} else {
			log.Printf("workflow starter: backpressure off: %d queued jobs, queue_max_pending %d", pending, r.queueMaxPending)
		}
	}
	if over {
		return 0
	}
	return int(r.queueMaxPending - pending)
}

// --- orchestrated tasks (Phase 7b) ---

// orchestratorTopics is the topic router as the orchestrator owner adapter
// uses it.
type orchestratorTopics interface {
	Destination(ctx context.Context, base behavior.ChatRef, in behavior.TopicIntent) behavior.ChatRef
	Recover(ctx context.Context, chat behavior.ChatRef, err error) (behavior.ChatRef, bool)
	NoteSent(c behavior.ChatRef)
}

// orchestratorStepSettings maps the orchestrator_* settings.
func orchestratorStepSettings(s settings.Settings) orchestrator.StepSettings {
	st := orchestrator.DefaultStepSettings()
	st.Caps = orchestrator.BudgetCaps{
		PlanIterations: int(s.OrchestratorMaxPlanIterations), Replans: int(s.OrchestratorMaxReplans),
		RepairAttempts: int(s.OrchestratorMaxRepairAttempts), Tokens: s.OrchestratorMaxTokens,
		Wall: time.Duration(s.OrchestratorMaxWallMinutes) * time.Minute,
	}
	st.MaxRepair = int(s.OrchestratorMaxRepair)
	return st
}

// registerOrchestratorSteps registers the orchestrated task step kinds:
// plan and evaluate use actor_model, classify uses triage_model; worker
// jobs go through the 7a job store, owner decisions through bound
// approvals. Read-only tasks run in process on the investigate executor
// (the Tier-2 read loop under the ClickUp source's tool policy, read tools
// only). The behavior-actions executor (Phase 10 REQ-10) turns clickup.write
// into a ClickUp draft the owner must confirm (never a direct post) and
// telegram.notify into a topic message; a draft that ends wakes its step.
// Worker jobs of an orchestrated execution get the /task topic messages,
// progress and Retry/Cancel (REQ-12).
func registerOrchestratorSteps(ports *orchestratorPorts, reg *workflow.Registry, pool *pgxpool.Pool, store *storage.WorkflowStore, s settings.Settings, ag agentServices,
	behaviors *storage.BehaviorStore, messenger behavior.Messenger, topics orchestratorTopics, jobs behavior.LocalTaskJobs, tasks *storage.WorkerTaskStore,
	integrations *storage.IntegrationRepository, redactor *agent.Redactor, drafts *behavior.ClickUpDrafts, queued behavior.WorkerJobQueued,
	gates *behavior.PolicyGates, sessions *storage.WorkSessionStore, sessionJobs behavior.SessionJobCreator) error {
	plans, err := storage.NewOrchestratorStore(pool)
	if err != nil {
		return err
	}
	routes, err := storage.NewOrchestratedTaskStore(pool, store)
	if err != nil {
		return err
	}
	investigateAudit, err := storage.NewWorkflowToolRunStore(pool)
	if err != nil {
		return err
	}
	template := orchestrator.NewOrchestrator(nil, s.ActorModel)
	template.ClassifyModel = s.TriageModel
	template.MaxRepair = int(s.OrchestratorMaxRepair)
	template.MinConfidence = s.OrchestratorMinConfidence
	owner := behavior.NewOrchestratorOwner(messenger, topics, behaviors)
	owner.ReportButton = drafts != nil
	executors := map[string]orchestrator.TaskExecutor{
		orchestrator.ExecutorInvestigate: &behavior.OrchestratorInvestigate{
			Policies:      behaviorPolicies{integrations: integrations, known: ag.known},
			Investigators: ag.investigators,
			Registry:      ag.reg, Sanitizer: redactor, Limits: ag.limits, Audit: investigateAudit,
			MaxInputTokens: s.MaxInputTokens, MaxOutputTokens: s.MaxOutputTokens,
		},
	}
	if drafts != nil {
		actions := &behavior.OrchestratorActions{Drafts: drafts, Owner: owner, Chat: owner.TopicChat}
		// github.merge (Phase 9): the merge tool under the policy engine,
		// audited on the execution; approvals are policy gates.
		if gates != nil && gates.Store != nil && ag.policy != nil {
			actions.Merge = &behavior.OrchestratorMerge{
				Registry: ag.reg, Audit: investigateAudit, Sanitizer: redactor, Limits: ag.limits,
				Policies: behaviorPolicies{integrations: integrations, known: ag.known},
				Engine:   ag.policy, Gates: gates,
			}
		}
		executors[orchestrator.ExecutorBehaviorActions] = actions
		drafts.OnFinished(behavior.OrchestratorDraftWaker(tasks))
	}
	steps := &orchestrator.Steps{
		Runtime: func(ctx context.Context, ws string) (orchestrator.AIRuntime, error) {
			p, err := ag.provider(ctx, ws)
			if err != nil {
				return nil, err
			}
			return llm.RuntimeFor(p)
		},
		Template: *template, Registry: orchestrator.NewCapabilityRegistry(), Plans: plans, Steps: store,
		Instructions: ag.conversations, Routes: routes,
		Repos:     behavior.OrchestratorRepos{Starter: tasks, Memory: tasks},
		Jobs:      behavior.OrchestratorJobs{Jobs: jobs, Routes: tasks, Queued: queued, Sessions: sessions, SessionRoutes: tasks, SessionJobs: sessionJobs},
		Owner:     owner,
		Executors: executors,
		Settings:  orchestratorStepSettings(s),
	}
	if err := steps.Register(reg); err != nil {
		return err
	}
	ports.Tasks, ports.Plans, ports.Routes = routes, plans, routes
	return nil
}

// orchestratorPorts are the orchestrator stores the Telegram inbox uses
// (/plan, start_task, /status). Both stay nil when the orchestrator is not
// registered.
type orchestratorPorts struct {
	Tasks  behavior.OrchestratedTaskStarter
	Plans  behavior.OrchestratorPlanReader
	Routes orchestrator.RouteReader
}

// Package settings holds the typed, validated global configuration stored
// in the app_settings table. Every key has a default.
package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Settings is the effective configuration.
type Settings struct {
	TriageModel, ActorModel, SummaryModel string
	AgentPollInterval                     time.Duration
	ToolTimeout, GitNetworkTimeout        time.Duration
	MaxInputTokens, MaxOutputTokens       int64
	// AllowDangerous is deprecated (Phase 9): still a known key, but it has
	// no effect; the policy rule set decides dangerous tools.
	AllowDangerous bool

	GitPath, BwrapPath, ReposDir, TmpDir string
	GitSandbox                           bool
	MaxCloneBytes                        int64

	DebounceWindow, DebounceMaxWait time.Duration
	NoticePollInterval              time.Duration
	NoticeRequestTimeout            time.Duration
	AnthropicCredential             string
	ListenAddr                      string
	LogLevel                        string        // debug | info | warn | error
	OwnerTelegramChatID             int64         // 0: not set
	OwnerTelegramUserID             int64         // 0: the owner chat is a private chat (user ID = chat ID)
	OwnerClickUpUserID              string        // empty: not set
	PublicBaseURL                   string        // empty: not set
	BehaviorWorkers                 int64         // concurrent behavior run executors
	BehaviorPollInterval            time.Duration // idle wait between behavior run claims
	BehaviorMaxTokens               int64         // run token budget when neither behavior nor profile sets one
	ClickUpChatPollInterval         time.Duration // wait between ClickUp Chat polls
	LLMProvider                     string        // anthropic (API key) | claude_cli | opencode_cli
	ClaudeCLIPath                   string        // empty: not set
	ClaudeCLITimeout                time.Duration // one Claude CLI call
	ClaudeCLIConcurrency            int64         // Claude CLI calls at once
	OpencodeCLIPath                 string        // empty: not set
	OpencodeCLITimeout              time.Duration // one opencode call
	OpencodeCLIConcurrency          int64         // opencode calls at once
	TelegramAssistant               bool          // owner free text goes to the LLM assistant
	TelegramMode                    string        // auto | webhook | poll: how Telegram updates arrive
	TelegramCommandTopic            string        // fixed topic name handled like General; empty: none
	TopicCloseStatuses              string        // comma-separated ClickUp status names that close a task topic
	MessageLinkRetentionDays        int64         // days a Telegram message to ClickUp comment link is kept
	ClickUpDraftExpiryHours         int64         // hours a ClickUp draft waits for the owner's confirm
	ShutdownTimeout                 time.Duration // SIGTERM drain bound for HTTP requests and in-flight job steps
	AssistantModel                  string        // the Telegram assistant's default Claude model id
	AssistantFastModel              string        // the Telegram assistant's fast Claude model id
	AssistantDeepModel              string        // the Telegram assistant's deep Claude model id
	AssistantHistoryTurns           int64         // recent exchanges sent to the assistant
	AssistantTimeout                time.Duration // one assistant answer, tool steps included
	AssistantRatePerMinute          int64         // assistant messages per chat per minute (runaway guard)
	WorkerMinClaudeLeft             int64         // % of a Claude limit a worker needs left to take a job
	WorkerMinDiskFree               int64         // bytes free under a worker's repos_dir to take a job
	WorkerMaxRAMUsed                int64         // % RAM in use above which a worker takes no job
	QuotaRefreshAfterSeconds        int64         // age after which a worker quota snapshot needs refresh
	OrchestratorMinConfidence       float64       // Classify confidence below which the orchestrator asks
	OrchestratorMaxRepair           int64         // repair attempts per orchestrator model call
	OrchestratorMaxPlanIterations   int64         // plan calls per orchestrated execution
	OrchestratorMaxReplans          int64         // replans per orchestrated execution
	OrchestratorMaxRepairAttempts   int64         // repair attempts per orchestrated execution
	OrchestratorMaxTokens           int64         // model tokens per orchestrated execution
	OrchestratorMaxWallMinutes      int64         // wall minutes per orchestrated execution
	QueueMaxPending                 int64         // queued workflow jobs above which new non-urgent executions are deferred
	WorkspaceMaxConcurrent          int64         // executions of one workspace running a step at once; 0 = off; owner work and resumes exempt
	LLMDailyBudgetUSD               float64       // model spend per UTC day; 0 = off
	MetricsAddr                     string        // loopback host:port of the /metrics listener; empty = off
	AlertsEnabled                   bool          // Telegram alerts for stuck and failed workflows (Phase 12 REQ-10)
	AlertStuckRunningMinutes        int64         // a processing job unchanged this long alerts "stuck running"
	AlertStuckQueuedMinutes         int64         // a pending job due this long alerts "stuck queued"
	RetentionEnabled                bool          // hourly bounded deletion of expired operational records
	RetentionMessageLogsDays        int64         // 0 keeps message logs forever
	RetentionToolRunsDays           int64         // 0 keeps tool runs forever
	RetentionPolicyDecisionsDays    int64         // 0 keeps policy decisions forever
	RetentionWorkflowDays           int64         // 0 keeps workflow executions forever
	RetentionOutboundDays           int64         // 0 keeps outbound records forever
}

// Store reads every stored setting.
type Store interface {
	All(ctx context.Context) (map[string]json.RawMessage, error)
}

type kind int

const (
	kString kind = iota
	kModel
	kDuration
	kInt
	kBool
	kAbsPath
	kGitPath
	kCredRef
	kAddr
	kDigits
	kPublicURL
	kEnum
	kExecPath
	kClaudeModel
	kStatusList
	kFloat
	kTopicName
	kLoopbackAddr
)

type spec struct {
	kind     kind
	def      any
	min, max float64  // ints; durations in seconds
	enum     []string // kEnum: the accepted values
	set      func(*Settings, any)
}

var (
	// claudeModelRe retains the existing provider model-id shape because
	// deployments may use provider-side aliases for the pipeline models.
	claudeModelRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,99}$`)
	// assistantClaudeModelRe is deliberately narrower: assistant_model is a
	// product-level Claude selection, not a provider alias.
	assistantClaudeModelRe = regexp.MustCompile(`^claude-[a-z0-9][a-z0-9.-]{0,92}$`)
	// opencodeModelRe: opencode provider/model[#variant] ids. The first
	// character is alphanumeric so an id can never look like a flag.
	opencodeModelRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[A-Za-z0-9._-]+(#[A-Za-z0-9._-]+)?$`)
	credRefRe       = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)
	digitsRe        = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
)

// maxChatID bounds Telegram chat IDs so they survive a JSON number exactly.
const maxChatID = 1 << 52

var specs = map[string]spec{
	"triage_model":                        {kind: kModel, def: "claude-haiku-5-5", set: func(s *Settings, v any) { s.TriageModel = v.(string) }},
	"actor_model":                         {kind: kModel, def: "claude-sonnet-5-5", set: func(s *Settings, v any) { s.ActorModel = v.(string) }},
	"summary_model":                       {kind: kModel, def: "claude-haiku-5-5", set: func(s *Settings, v any) { s.SummaryModel = v.(string) }},
	"agent_poll_interval":                 {kind: kDuration, def: time.Second, min: 0.1, max: 60, set: func(s *Settings, v any) { s.AgentPollInterval = v.(time.Duration) }},
	"tool_timeout":                        {kind: kDuration, def: 30 * time.Second, min: 1, max: 600, set: func(s *Settings, v any) { s.ToolTimeout = v.(time.Duration) }},
	"git_network_timeout":                 {kind: kDuration, def: 120 * time.Second, min: 1, max: 1800, set: func(s *Settings, v any) { s.GitNetworkTimeout = v.(time.Duration) }},
	"max_input_tokens":                    {kind: kInt, def: int64(60000), min: 1000, max: 2_000_000, set: func(s *Settings, v any) { s.MaxInputTokens = v.(int64) }},
	"max_output_tokens":                   {kind: kInt, def: int64(6000), min: 100, max: 200_000, set: func(s *Settings, v any) { s.MaxOutputTokens = v.(int64) }},
	"allow_dangerous":                     {kind: kBool, def: false, set: func(s *Settings, v any) { s.AllowDangerous = v.(bool) }},
	"git_path":                            {kind: kGitPath, def: "", set: func(s *Settings, v any) { s.GitPath = v.(string) }},
	"bwrap_path":                          {kind: kExecPath, def: "/usr/bin/bwrap", set: func(s *Settings, v any) { s.BwrapPath = v.(string) }},
	"git_sandbox":                         {kind: kBool, def: true, set: func(s *Settings, v any) { s.GitSandbox = v.(bool) }},
	"repos_dir":                           {kind: kAbsPath, def: "/var/lib/nexus-hub/repos", set: func(s *Settings, v any) { s.ReposDir = v.(string) }},
	"tmp_dir":                             {kind: kAbsPath, def: "/var/lib/nexus-hub/tmp", set: func(s *Settings, v any) { s.TmpDir = v.(string) }},
	"max_clone_bytes":                     {kind: kInt, def: int64(2 << 30), min: 1 << 20, max: 100 << 30, set: func(s *Settings, v any) { s.MaxCloneBytes = v.(int64) }},
	"debounce_window":                     {kind: kDuration, def: 8 * time.Second, min: 1, max: 300, set: func(s *Settings, v any) { s.DebounceWindow = v.(time.Duration) }},
	"debounce_max_wait":                   {kind: kDuration, def: 30 * time.Second, min: 1, max: 1800, set: func(s *Settings, v any) { s.DebounceMaxWait = v.(time.Duration) }},
	"notice_poll_interval":                {kind: kDuration, def: time.Second, min: 0.1, max: 30, set: func(s *Settings, v any) { s.NoticePollInterval = v.(time.Duration) }},
	"notice_request_timeout":              {kind: kDuration, def: 10 * time.Second, min: 1, max: 30, set: func(s *Settings, v any) { s.NoticeRequestTimeout = v.(time.Duration) }},
	"anthropic_credential":                {kind: kCredRef, def: "anthropic", set: func(s *Settings, v any) { s.AnthropicCredential = v.(string) }},
	"listen_addr":                         {kind: kAddr, def: ":8080", set: func(s *Settings, v any) { s.ListenAddr = v.(string) }},
	"log_level":                           {kind: kEnum, def: "info", enum: []string{"debug", "info", "warn", "error"}, set: func(s *Settings, v any) { s.LogLevel = v.(string) }},
	"owner_telegram_chat_id":              {kind: kInt, def: int64(0), min: -maxChatID, max: maxChatID, set: func(s *Settings, v any) { s.OwnerTelegramChatID = v.(int64) }},
	"owner_telegram_user_id":              {kind: kInt, def: int64(0), min: 0, max: maxChatID, set: func(s *Settings, v any) { s.OwnerTelegramUserID = v.(int64) }},
	"owner_clickup_user_id":               {kind: kDigits, def: "", set: func(s *Settings, v any) { s.OwnerClickUpUserID = v.(string) }},
	"behavior_workers":                    {kind: kInt, def: int64(2), min: 1, max: 8, set: func(s *Settings, v any) { s.BehaviorWorkers = v.(int64) }},
	"behavior_poll_interval":              {kind: kDuration, def: time.Second, min: 0.1, max: 60, set: func(s *Settings, v any) { s.BehaviorPollInterval = v.(time.Duration) }},
	"behavior_max_tokens":                 {kind: kInt, def: int64(100000), min: 1000, max: 1_000_000, set: func(s *Settings, v any) { s.BehaviorMaxTokens = v.(int64) }},
	"clickup_chat_poll_interval":          {kind: kDuration, def: 30 * time.Second, min: 10, max: 600, set: func(s *Settings, v any) { s.ClickUpChatPollInterval = v.(time.Duration) }},
	"public_base_url":                     {kind: kPublicURL, def: "", set: func(s *Settings, v any) { s.PublicBaseURL = v.(string) }},
	"llm_provider":                        {kind: kEnum, def: LLMProviderAnthropic, enum: []string{LLMProviderAnthropic, LLMProviderClaudeCLI, LLMProviderOpencodeCLI}, set: func(s *Settings, v any) { s.LLMProvider = v.(string) }},
	"claude_cli_path":                     {kind: kExecPath, def: "", set: func(s *Settings, v any) { s.ClaudeCLIPath = v.(string) }},
	"claude_cli_timeout":                  {kind: kDuration, def: 120 * time.Second, min: 5, max: 1800, set: func(s *Settings, v any) { s.ClaudeCLITimeout = v.(time.Duration) }},
	"claude_cli_concurrency":              {kind: kInt, def: int64(1), min: 1, max: 4, set: func(s *Settings, v any) { s.ClaudeCLIConcurrency = v.(int64) }},
	"opencode_cli_path":                   {kind: kExecPath, def: "", set: func(s *Settings, v any) { s.OpencodeCLIPath = v.(string) }},
	"opencode_cli_timeout":                {kind: kDuration, def: 120 * time.Second, min: 5, max: 1800, set: func(s *Settings, v any) { s.OpencodeCLITimeout = v.(time.Duration) }},
	"opencode_cli_concurrency":            {kind: kInt, def: int64(1), min: 1, max: 4, set: func(s *Settings, v any) { s.OpencodeCLIConcurrency = v.(int64) }},
	"telegram_assistant":                  {kind: kBool, def: true, set: func(s *Settings, v any) { s.TelegramAssistant = v.(bool) }},
	"assistant_model":                     {kind: kClaudeModel, def: "claude-sonnet-5-5", set: func(s *Settings, v any) { s.AssistantModel = v.(string) }},
	"assistant_fast_model":                {kind: kClaudeModel, def: "claude-haiku-5-5", set: func(s *Settings, v any) { s.AssistantFastModel = v.(string) }},
	"assistant_deep_model":                {kind: kClaudeModel, def: "claude-opus-5-5", set: func(s *Settings, v any) { s.AssistantDeepModel = v.(string) }},
	"assistant_history_turns":             {kind: kInt, def: int64(6), min: 1, max: 20, set: func(s *Settings, v any) { s.AssistantHistoryTurns = v.(int64) }},
	"assistant_timeout":                   {kind: kDuration, def: 180 * time.Second, min: 10, max: 900, set: func(s *Settings, v any) { s.AssistantTimeout = v.(time.Duration) }},
	"assistant_rate_per_minute":           {kind: kInt, def: int64(30), min: 1, max: 120, set: func(s *Settings, v any) { s.AssistantRatePerMinute = v.(int64) }},
	"topic_close_statuses":                {kind: kStatusList, def: "complete,closed,done", set: func(s *Settings, v any) { s.TopicCloseStatuses = v.(string) }},
	"worker_min_claude_left":              {kind: kInt, def: int64(10), min: 0, max: 100, set: func(s *Settings, v any) { s.WorkerMinClaudeLeft = v.(int64) }},
	"worker_min_disk_free":                {kind: kInt, def: int64(5 << 30), min: 0, max: 1 << 44, set: func(s *Settings, v any) { s.WorkerMinDiskFree = v.(int64) }},
	"worker_max_ram_used":                 {kind: kInt, def: int64(90), min: 1, max: 100, set: func(s *Settings, v any) { s.WorkerMaxRAMUsed = v.(int64) }},
	"quota_refresh_after_seconds":         {kind: kInt, def: int64(600), min: 60, max: 86400, set: func(s *Settings, v any) { s.QuotaRefreshAfterSeconds = v.(int64) }},
	"orchestrator_min_confidence":         {kind: kFloat, def: 0.6, min: 0.01, max: 1, set: func(s *Settings, v any) { s.OrchestratorMinConfidence = v.(float64) }},
	"orchestrator_max_repair":             {kind: kInt, def: int64(2), min: 0, max: 5, set: func(s *Settings, v any) { s.OrchestratorMaxRepair = v.(int64) }},
	"orchestrator_max_plan_iterations":    {kind: kInt, def: int64(3), min: 1, max: 10, set: func(s *Settings, v any) { s.OrchestratorMaxPlanIterations = v.(int64) }},
	"orchestrator_max_replans":            {kind: kInt, def: int64(2), min: 0, max: 10, set: func(s *Settings, v any) { s.OrchestratorMaxReplans = v.(int64) }},
	"orchestrator_max_repair_attempts":    {kind: kInt, def: int64(2), min: 0, max: 20, set: func(s *Settings, v any) { s.OrchestratorMaxRepairAttempts = v.(int64) }},
	"orchestrator_max_tokens":             {kind: kInt, def: int64(80000), min: 1000, max: 2_000_000, set: func(s *Settings, v any) { s.OrchestratorMaxTokens = v.(int64) }},
	"orchestrator_max_wall_minutes":       {kind: kInt, def: int64(90), min: 1, max: 1440, set: func(s *Settings, v any) { s.OrchestratorMaxWallMinutes = v.(int64) }},
	"message_link_retention_days":         {kind: kInt, def: int64(30), min: 1, max: 3650, set: func(s *Settings, v any) { s.MessageLinkRetentionDays = v.(int64) }},
	"clickup_draft_expiry_hours":          {kind: kInt, def: int64(24), min: 1, max: 168, set: func(s *Settings, v any) { s.ClickUpDraftExpiryHours = v.(int64) }},
	"telegram_command_topic":              {kind: kTopicName, def: "", set: func(s *Settings, v any) { s.TelegramCommandTopic = v.(string) }},
	"shutdown_timeout":                    {kind: kDuration, def: 25 * time.Second, min: 1, max: 80, set: func(s *Settings, v any) { s.ShutdownTimeout = v.(time.Duration) }},
	"queue_max_pending":                   {kind: kInt, def: int64(500), min: 1, max: 1_000_000, set: func(s *Settings, v any) { s.QueueMaxPending = v.(int64) }},
	"workspace_max_concurrent_executions": {kind: kInt, def: int64(4), min: 0, max: 64, set: func(s *Settings, v any) { s.WorkspaceMaxConcurrent = v.(int64) }},
	"llm_daily_budget_usd":                {kind: kFloat, def: 0.0, min: 0, max: 1_000_000, set: func(s *Settings, v any) { s.LLMDailyBudgetUSD = v.(float64) }},
	"metrics_addr":                        {kind: kLoopbackAddr, def: "127.0.0.1:9090", set: func(s *Settings, v any) { s.MetricsAddr = v.(string) }},
	"alerts_enabled":                      {kind: kBool, def: true, set: func(s *Settings, v any) { s.AlertsEnabled = v.(bool) }},
	"alert_stuck_running_minutes":         {kind: kInt, def: int64(15), min: 1, max: 1440, set: func(s *Settings, v any) { s.AlertStuckRunningMinutes = v.(int64) }},
	"alert_stuck_queued_minutes":          {kind: kInt, def: int64(30), min: 1, max: 1440, set: func(s *Settings, v any) { s.AlertStuckQueuedMinutes = v.(int64) }},
	"retention_enabled":                   {kind: kBool, def: true, set: func(s *Settings, v any) { s.RetentionEnabled = v.(bool) }},
	"retention_message_logs_days":         {kind: kInt, def: int64(30), min: 0, max: 3650, set: func(s *Settings, v any) { s.RetentionMessageLogsDays = v.(int64) }},
	"retention_tool_runs_days":            {kind: kInt, def: int64(90), min: 0, max: 3650, set: func(s *Settings, v any) { s.RetentionToolRunsDays = v.(int64) }},
	"retention_policy_decisions_days":     {kind: kInt, def: int64(180), min: 0, max: 3650, set: func(s *Settings, v any) { s.RetentionPolicyDecisionsDays = v.(int64) }},
	"retention_workflow_days":             {kind: kInt, def: int64(90), min: 0, max: 3650, set: func(s *Settings, v any) { s.RetentionWorkflowDays = v.(int64) }},
	"retention_outbound_days":             {kind: kInt, def: int64(30), min: 0, max: 3650, set: func(s *Settings, v any) { s.RetentionOutboundDays = v.(int64) }},
	"telegram_mode":                       {kind: kEnum, def: TelegramModeAuto, enum: []string{TelegramModeAuto, TelegramModeWebhook, TelegramModePoll}, set: func(s *Settings, v any) { s.TelegramMode = v.(string) }},
}

// modelKeys are the settings that hold a model id, in report order.
var modelKeys = []string{"triage_model", "actor_model", "summary_model"}

// LLM provider values of llm_provider.
const (
	LLMProviderAnthropic   = "anthropic"
	LLMProviderClaudeCLI   = "claude_cli"
	LLMProviderOpencodeCLI = "opencode_cli"
)

// Telegram update delivery values of telegram_mode.
const (
	TelegramModeAuto    = "auto"    // poll when public_base_url is empty, otherwise webhook
	TelegramModeWebhook = "webhook" // Telegram posts to the webhook only
	TelegramModePoll    = "poll"    // the hub long-polls getUpdates
)

// TelegramPolling reports whether the hub receives Telegram updates by long
// polling: telegram_mode poll, or auto with no public_base_url.
func (s Settings) TelegramPolling() bool {
	switch s.TelegramMode {
	case TelegramModePoll:
		return true
	case TelegramModeWebhook:
		return false
	}
	return s.PublicBaseURL == ""
}

// maxModelIDLen bounds any model id.
const maxModelIDLen = 200

// IsClaudeModelID reports whether m has the shape of a Claude model id
// (for llm_provider anthropic and claude_cli).
func IsClaudeModelID(m string) bool { return claudeModelRe.MatchString(m) }

// IsOpencodeModelID reports whether m has the shape of an opencode
// provider/model[#variant] id (for llm_provider opencode_cli).
func IsOpencodeModelID(m string) bool {
	return len(m) <= maxModelIDLen && opencodeModelRe.MatchString(m)
}

// IsModelID reports whether m has either accepted model id shape.
func IsModelID(m string) bool { return IsClaudeModelID(m) || IsOpencodeModelID(m) }

// ModelFitsProvider reports whether model id m has the shape provider
// expects.
func ModelFitsProvider(provider, m string) bool {
	if provider == LLMProviderOpencodeCLI {
		return IsOpencodeModelID(m)
	}
	return IsClaudeModelID(m)
}

// modelMismatches lists the model settings of s that do not fit its
// provider.
func modelMismatches(s Settings) []string {
	vals := map[string]string{"triage_model": s.TriageModel, "actor_model": s.ActorModel, "summary_model": s.SummaryModel}
	var bad []string
	for _, k := range modelKeys {
		if !ModelFitsProvider(s.LLMProvider, vals[k]) {
			bad = append(bad, k)
		}
	}
	return bad
}

// deprecated maps a retired key to the note shown for it. The key stays
// known (stored values still load) but has no effect.
var deprecated = map[string]string{
	"allow_dangerous": "deprecated: no effect; the policy rule set decides dangerous tools (nh policy)",
}

// Deprecated returns the note of a retired key, if key is one.
func Deprecated(key string) (string, bool) {
	n, ok := deprecated[key]
	return n, ok
}

// Keys lists every known setting key, sorted.
func Keys() []string {
	out := make([]string, 0, len(specs))
	for k := range specs {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Defaults returns the settings with no stored overrides.
func Defaults() Settings {
	var s Settings
	for _, sp := range specs {
		sp.set(&s, sp.def)
	}
	return s
}

// Load applies stored values over the defaults; any invalid or unknown
// stored value is an error (never silently replaced by a default).
func Load(ctx context.Context, store Store) (Settings, error) {
	s := Defaults()
	stored, err := store.All(ctx)
	if err != nil {
		return s, errors.New("settings: load failed")
	}
	for key, raw := range stored {
		v, err := parse(key, raw)
		if err != nil {
			return s, err
		}
		specs[key].set(&s, v)
	}
	if s.DebounceWindow > s.DebounceMaxWait {
		return s, errors.New("settings: debounce_window must not exceed debounce_max_wait")
	}
	if s.LLMProvider == LLMProviderClaudeCLI && s.ClaudeCLIPath == "" {
		return s, errors.New("settings: llm_provider claude_cli needs claude_cli_path")
	}
	if s.LLMProvider == LLMProviderOpencodeCLI && s.OpencodeCLIPath == "" {
		return s, errors.New("settings: llm_provider opencode_cli needs opencode_cli_path")
	}
	if bad := modelMismatches(s); len(bad) > 0 {
		shape := "Claude model ids (for example claude-haiku-5-5)"
		if s.LLMProvider == LLMProviderOpencodeCLI {
			shape = "provider/model ids (for example openai/gpt-6-luna)"
		}
		return s, fmt.Errorf("settings: llm_provider %s needs %s; does not fit: %s", s.LLMProvider, shape, strings.Join(bad, ", "))
	}
	return s, nil
}

// Validate checks a raw JSON value for key. A non-empty executable path
// must also name an existing executable file now; Load checks only its
// form, so a binary removed later surfaces as llm_unconfigured at call
// time instead of stopping the server.
func Validate(key string, raw json.RawMessage) error {
	v, err := parse(key, raw)
	if err != nil {
		return err
	}
	if specs[key].kind == kExecPath {
		if p := v.(string); p != "" && !isExecutable(p) {
			return fmt.Errorf("settings: %s is not an executable file", key)
		}
	}
	return nil
}

func isExecutable(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
}

func parse(key string, raw json.RawMessage) (any, error) {
	sp, ok := specs[key]
	if !ok {
		return nil, fmt.Errorf("settings: unknown key %q", key)
	}
	bad := fmt.Errorf("settings: invalid value for %s", key)
	// JSON null decodes to the zero value without an error; a number or a
	// duration must be given explicitly.
	if (sp.kind == kInt || sp.kind == kFloat || sp.kind == kDuration) && string(bytes.TrimSpace(raw)) == "null" {
		return nil, bad
	}
	switch sp.kind {
	case kBool:
		var b bool
		if json.Unmarshal(raw, &b) != nil {
			return nil, bad
		}
		return b, nil
	case kInt:
		var f float64
		if json.Unmarshal(raw, &f) != nil || f != math.Trunc(f) || f < sp.min || f > sp.max {
			return nil, bad
		}
		return int64(f), nil
	case kFloat:
		var f float64
		if json.Unmarshal(raw, &f) != nil || math.IsNaN(f) || f < sp.min || f > sp.max {
			return nil, bad
		}
		return f, nil
	case kDuration:
		var str string
		if json.Unmarshal(raw, &str) != nil {
			return nil, bad
		}
		d, err := time.ParseDuration(str)
		if err != nil || d.Seconds() < sp.min || d.Seconds() > sp.max {
			return nil, bad
		}
		return d, nil
	}
	var str string
	if json.Unmarshal(raw, &str) != nil {
		return nil, bad
	}
	switch sp.kind {
	case kModel:
		if !IsModelID(str) {
			return nil, bad
		}
	case kClaudeModel:
		if !assistantClaudeModelRe.MatchString(str) {
			return nil, bad
		}
	case kAbsPath:
		if !filepath.IsAbs(str) || filepath.Clean(str) != str || str == "/" {
			return nil, bad
		}
	case kGitPath:
		if str != "" && (!filepath.IsAbs(str) || filepath.Base(str) != "git") {
			return nil, bad
		}
	case kCredRef:
		if !credRefRe.MatchString(str) {
			return nil, bad
		}
	case kAddr:
		if _, port, err := net.SplitHostPort(str); err != nil || port == "" {
			return nil, bad
		}
	case kLoopbackAddr:
		if str != "" && !ValidLoopbackAddr(str) {
			return nil, bad
		}
	case kDigits:
		if str != "" && !digitsRe.MatchString(str) {
			return nil, bad
		}
	case kPublicURL:
		if str != "" && !validPublicURL(str) {
			return nil, bad
		}
	case kEnum:
		ok := false
		for _, e := range sp.enum {
			ok = ok || str == e
		}
		if !ok {
			return nil, bad
		}
	case kStatusList:
		if !validStatusList(str) {
			return nil, bad
		}
	case kTopicName:
		if str != "" && !validTopicName(str) {
			return nil, bad
		}
	case kExecPath:
		if str != "" && (!filepath.IsAbs(str) || filepath.Clean(str) != str || str == "/" || strings.ContainsRune(str, 0)) {
			return nil, bad
		}
	}
	return str, nil
}

// ValidLoopbackAddr accepts host:port whose host is a loopback IP literal
// (127.0.0.0/8 or ::1) or "localhost", with a port 1-65535. The metrics
// listener is never bound to a public or wildcard address.
func ValidLoopbackAddr(str string) bool {
	host, port, err := net.SplitHostPort(str)
	if err != nil || port == "" {
		return false
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// validTopicName accepts a fixed Telegram topic name: 1-64 bytes of valid
// UTF-8, trimmed, without control characters, and not a report topic mode
// (task, workflow, general).
func validTopicName(str string) bool {
	if str != strings.TrimSpace(str) || str == "" || len(str) > 64 || !utf8.ValidString(str) {
		return false
	}
	switch str {
	case "task", "workflow", "general":
		return false
	}
	for _, r := range str {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return false
		}
	}
	return true
}

// validStatusList accepts 1-20 comma-separated status names of 1-40 printable
// characters (runes) each, without control characters.
func validStatusList(str string) bool {
	parts := strings.Split(str, ",")
	if len(parts) > 20 {
		return false
	}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || utf8.RuneCountInString(p) > 40 {
			return false
		}
		for _, r := range p {
			if r < 0x20 || r == 0x7f {
				return false
			}
		}
	}
	return true
}

// validPublicURL accepts an absolute https URL with a host, an optional
// path without a trailing slash, and no credentials, query or fragment.
func validPublicURL(str string) bool {
	if strings.ContainsAny(str, "?#") {
		return false
	}
	u, err := url.Parse(str)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || len(str) > 512 {
		return false
	}
	return u.Path == "" || (u.Path[0] == '/' && u.Path[len(u.Path)-1] != '/')
}

// ParseCLIValue converts command-line text to the stored JSON for key and
// validates it.
func ParseCLIValue(key, text string) (json.RawMessage, error) {
	sp, ok := specs[key]
	if !ok {
		return nil, fmt.Errorf("settings: unknown key %q", key)
	}
	var raw json.RawMessage
	switch sp.kind {
	case kBool:
		b, err := strconv.ParseBool(text)
		if err != nil {
			return nil, fmt.Errorf("settings: invalid value for %s", key)
		}
		raw, _ = json.Marshal(b)
	case kInt:
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("settings: invalid value for %s", key)
		}
		raw, _ = json.Marshal(n)
	case kFloat:
		f, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, fmt.Errorf("settings: invalid value for %s", key)
		}
		raw, _ = json.Marshal(f)
	default:
		raw, _ = json.Marshal(text)
	}
	if err := Validate(key, raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DefaultJSON is the stored-JSON form of key's default value.
func DefaultJSON(key string) (json.RawMessage, error) {
	sp, ok := specs[key]
	if !ok {
		return nil, fmt.Errorf("settings: unknown key %q", key)
	}
	v := sp.def
	if d, isDur := v.(time.Duration); isDur {
		v = d.String()
	}
	return json.Marshal(v)
}

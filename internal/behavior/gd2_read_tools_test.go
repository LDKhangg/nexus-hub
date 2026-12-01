package behavior

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	agenttools "github.com/LDKhangg/nexus-hub/internal/agent/tools"
	"github.com/LDKhangg/nexus-hub/internal/domain"
	"github.com/LDKhangg/nexus-hub/internal/tenant"
)

// gd2Tool is a fake integration tool that records how it was called.
type gd2Tool struct {
	spec  agenttools.ToolSpec
	mu    sync.Mutex
	calls []agenttools.Call
}

func (t *gd2Tool) Spec() agenttools.ToolSpec { return t.spec }
func (t *gd2Tool) Run(_ context.Context, c agenttools.Call) (agenttools.ToolOutput, error) {
	t.mu.Lock()
	t.calls = append(t.calls, c)
	t.mu.Unlock()
	return agenttools.ToolOutput{Text: "repo data", Summary: "ok"}, nil
}
func (t *gd2Tool) count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.calls)
}

// gd2RepoTool adds the repo scope the GitHub tools have.
type gd2RepoTool struct{ *gd2Tool }

func (t gd2RepoTool) Repo(in json.RawMessage) (string, error) {
	var v struct{ Repo string }
	if err := json.Unmarshal(in, &v); err != nil || v.Repo == "" {
		return "", errors.New("bad repo")
	}
	return v.Repo, nil
}

type gd2Policies struct {
	cfg tenant.AgentConfig
	err error
}

func (p gd2Policies) RunPolicy(context.Context, string, string) (tenant.AgentConfig, error) {
	return p.cfg, p.err
}

type gd2Sanitizer struct{}

func (gd2Sanitizer) CleanOutbound(s string, _ bool) string { return s }

var gd2GitHubReads = []string{toolGitHubPRView, toolGitHubPRChecks, toolGitHubPRFiles, toolGitHubIssueView}

type gd2ReadEnv struct {
	*p4Env
	model  *p6aModel
	reads  map[string]*gd2Tool
	write  *gd2Tool
	policy tenant.AgentConfig
}

func newGD2ReadEnv(t *testing.T, responses ...*domain.ToolResponse) *gd2ReadEnv {
	t.Helper()
	r := &gd2ReadEnv{model: &p6aModel{tools: responses}, reads: map[string]*gd2Tool{}}
	r.p4Env = p6aEnv(r.model)
	var all []agenttools.Tool
	for _, name := range gd2GitHubReads {
		tl := &gd2Tool{spec: agenttools.ToolSpec{Name: name, Tier: tenant.TierRead, InputSchema: json.RawMessage(`{"type":"object"}`)}}
		r.reads[name] = tl
		all = append(all, gd2RepoTool{tl})
	}
	click := &gd2Tool{spec: agenttools.ToolSpec{Name: toolClickUpReadTask, Tier: tenant.TierRead, InputSchema: json.RawMessage(`{"type":"object"}`)}}
	r.reads[toolClickUpReadTask] = click
	all = append(all, click)
	r.write = &gd2Tool{spec: agenttools.ToolSpec{Name: "github_create_pr", Tier: tenant.TierWrite, InputSchema: json.RawMessage(`{"type":"object"}`)}}
	all = append(all, gd2RepoTool{r.write})
	reg, err := agenttools.NewRegistry(all...)
	if err != nil {
		t.Fatal(err)
	}
	r.policy = tenant.AgentConfig{ClickUpTokenRef: "clickup", Tools: tenant.ToolPolicyConfig{
		Enabled:  append(append([]string{}, gd2GitHubReads...), toolClickUpReadTask, "github_create_pr"),
		Accounts: map[string]tenant.GitHubAccount{"acct": {Name: "acct"}},
		Repos:    map[string]tenant.RepoGrant{"o/r": {Repo: "o/r", Account: "acct", Allow: []string{"github_create_pr"}}},
	}}
	r.assistant.Registry, r.assistant.ToolSanitizer = reg, gd2Sanitizer{}
	r.assistant.Policies = gd2Policies{cfg: r.policy}
	return r
}

func gd2Calls(names ...string) *domain.ToolResponse {
	resp := &domain.ToolResponse{Stop: domain.StopToolUse}
	for i, n := range names {
		repo := "o/r"
		if strings.HasPrefix(n, "!") {
			n, repo = n[1:], "x/y"
		}
		resp.Calls = append(resp.Calls, domain.ToolCall{ID: "c" + string(rune('1'+i)), Name: n, Input: json.RawMessage(`{"repo":"` + repo + `","number":1}`)})
	}
	return resp
}

// TC-22 (REQ-7): all four GitHub reads run through the read-only executor with
// the workspace's repo grant; no write tool is offered or runnable.
func TestGD2GitHubReadToolsUseReadOnlyExecutorAndGrant(t *testing.T) {
	r := newGD2ReadEnv(t,
		gd2Calls(append(append([]string{}, gd2GitHubReads...), "github_create_pr")...),
		&domain.ToolResponse{Text: "xong", Stop: domain.StopEndTurn})
	if out := r.say(t, "xem PR o/r#1 giúp"); out.code != "assistant_answer" {
		t.Fatalf("out=%+v", out)
	}
	offered := gd2ToolNames(r.model.toolReqs[0].Tools)
	for _, name := range append(append([]string{}, gd2GitHubReads...), toolClickUpReadTask) {
		if !offered[name] {
			t.Errorf("%s not offered", name)
		}
	}
	if offered["github_create_pr"] {
		t.Fatal("write tool offered to the assistant")
	}
	for _, name := range gd2GitHubReads {
		tl := r.reads[name]
		if tl.count() != 1 {
			t.Fatalf("%s calls=%d", name, tl.count())
		}
		call := tl.calls[0]
		if call.Repo == nil || call.Repo.Repo != "o/r" || call.Account == nil || call.Account.Name != "acct" || len(call.Repo.Allow) != 0 || call.WorkspaceID != p4WS {
			t.Fatalf("%s call=%+v grant=%+v", name, call, call.Repo)
		}
	}
	if r.write.count() != 0 {
		t.Fatal("write tool ran")
	}
	results := gd2LastUserTurn(t, r.model.toolReqs[1]).Results
	if len(results) != 5 || !results[4].IsError {
		t.Fatalf("model-requested write tool was not refused: %+v", results)
	}
}

// TC-23 (REQ-7): an ungranted repository is refused with the policy error and
// never reaches the tool; without a read policy no external tool is offered.
func TestGD2GitHubReadToolsRefuseUngrantedAndHideWithoutPolicy(t *testing.T) {
	t.Run("ungranted repository", func(t *testing.T) {
		r := newGD2ReadEnv(t, gd2Calls("!"+toolGitHubPRView), &domain.ToolResponse{Text: "không có quyền", Stop: domain.StopEndTurn})
		r.say(t, "xem PR x/y#1")
		if r.reads[toolGitHubPRView].count() != 0 {
			t.Fatal("tool ran for an ungranted repository")
		}
		results := gd2LastUserTurn(t, r.model.toolReqs[1]).Results
		if len(results) != 1 || !results[0].IsError || !strings.Contains(results[0].Content, "repo_not_configured") {
			t.Fatalf("results=%+v", results)
		}
	})
	hidden := map[string]func(r *gd2ReadEnv){
		"policy unreadable": func(r *gd2ReadEnv) { r.assistant.Policies = gd2Policies{err: errors.New("db down")} },
		"no policy source":  func(r *gd2ReadEnv) { r.assistant.Policies = nil },
		"no registry":       func(r *gd2ReadEnv) { r.assistant.Registry = nil },
		"no sanitizer":      func(r *gd2ReadEnv) { r.assistant.ToolSanitizer = nil },
		"no tools enabled": func(r *gd2ReadEnv) {
			r.assistant.Policies = gd2Policies{cfg: tenant.AgentConfig{Tools: tenant.ToolPolicyConfig{Repos: r.policy.Tools.Repos, Accounts: r.policy.Tools.Accounts}}}
		},
		"only a write tool enabled": func(r *gd2ReadEnv) {
			cfg := r.policy
			cfg.Tools.Enabled = []string{"github_create_pr"}
			r.assistant.Policies = gd2Policies{cfg: cfg}
		},
	}
	for name, mutate := range hidden {
		t.Run(name, func(t *testing.T) {
			r := newGD2ReadEnv(t, gd2Calls(toolGitHubPRView), &domain.ToolResponse{Text: "xong", Stop: domain.StopEndTurn})
			mutate(r)
			r.say(t, "xem PR o/r#1")
			offered := gd2ToolNames(r.model.toolReqs[0].Tools)
			for _, n := range append(append([]string{}, gd2GitHubReads...), toolClickUpReadTask, "github_create_pr") {
				if offered[n] {
					t.Fatalf("%s offered", n)
				}
			}
			// A model that calls a hidden tool anyway gets the fixed refusal.
			results := gd2LastUserTurn(t, r.model.toolReqs[1]).Results
			if len(results) != 1 || !results[0].IsError || results[0].Content != toolMsgNotAvailable {
				t.Fatalf("results=%+v", results)
			}
			if r.reads[toolGitHubPRView].count() != 0 {
				t.Fatal("hidden tool ran")
			}
		})
	}
}

// TC-28 (REQ-8): a pasted ClickUp comment URL, or a reply to a message that
// shows a comment, gives the model only the IDs and points it at
// clickup_read_task.
func TestGD2ClickUpCommentContextIsIDsOnly(t *testing.T) {
	t.Run("pasted URL", func(t *testing.T) {
		m := &p6aModel{}
		e := p6aEnv(m)
		e.say(t, "xem https://app.clickup.com/t/86abc?comment=Af12 giúp")
		turn := gd2LastUserTurn(t, m.toolReqs[0])
		want := "[Context] ClickUp comment Af12 on task 86abc; use clickup_read_task.\nxem https://app.clickup.com/t/86abc?comment=Af12 giúp"
		if turn.Text != want {
			t.Fatalf("owner turn=%q", turn.Text)
		}
	})
	t.Run("lookalike URL adds nothing", func(t *testing.T) {
		m := &p6aModel{}
		e := p6aEnv(m)
		text := "xem https://app.clickup.com.evil.test/t/86abc?comment=Af12"
		e.say(t, text)
		if turn := gd2LastUserTurn(t, m.toolReqs[0]); turn.Text != text {
			t.Fatalf("owner turn=%q", turn.Text)
		}
	})
	t.Run("reply to a comment message", func(t *testing.T) {
		e := newB1Env(b1States(0))
		e.w.d.CommentLinks = &gd2Links{byMsg: map[int64]CommentLink{9: {WorkspaceID: p4WS, IntegrationID: b1Bot, ChatID: b1Chat, MessageID: 9, TaskID: "86abc", CommentID: "Af12"}}}
		if out := e.say(t, 0, 9, "trả lời giúp"); out.code != "assistant_queued" {
			t.Fatalf("out=%+v", out)
		}
		job, ok := e.job()
		want := "[Context] ClickUp comment Af12 on task 86abc; use clickup_read_task.\n" + replyCommentContext("86abc")
		if !ok || job.replyContext != want || job.text != "trả lời giúp" {
			t.Fatalf("job=%+v", job)
		}
	})
	t.Run("tool is read tier", func(t *testing.T) {
		r := newGD2ReadEnv(t)
		for _, tl := range r.assistant.Registry.Specs([]string{toolClickUpReadTask}) {
			if tl.Tier != tenant.TierRead {
				t.Fatalf("tier=%v", tl.Tier)
			}
		}
		if desc := assistantExternalTools[toolClickUpReadTask]; !strings.Contains(desc, "cannot write") {
			t.Fatalf("description=%q", desc)
		}
	})
}

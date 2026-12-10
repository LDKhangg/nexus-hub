package main

import (
	"context"
	"errors"
	"log"
	"strings"

	githubapi "github.com/LDKhangg/nexus-hub/internal/adapters/github"
	"github.com/LDKhangg/nexus-hub/internal/adapters/netguard"
	"github.com/LDKhangg/nexus-hub/internal/adapters/storage"
	githubtools "github.com/LDKhangg/nexus-hub/internal/adapters/tools/github"
	"github.com/LDKhangg/nexus-hub/internal/agent"
	"github.com/LDKhangg/nexus-hub/internal/behavior"
	"github.com/LDKhangg/nexus-hub/internal/secrets"
	"github.com/LDKhangg/nexus-hub/internal/settings"
	"github.com/LDKhangg/nexus-hub/internal/tenant"
)

// msgSessionCIUnreadable is what the helper gets when GitHub cannot be read.
const msgSessionCIUnreadable = "Không đọc được CI từ GitHub lúc này."

// sessionCI answers `nexus ci` from the GitHub App reader of the repo's
// grant account.
type sessionCI struct {
	api      githubtools.API
	policies behavior.PolicySource
}

func buildSessionCI(s settings.Settings, resolver *secrets.Resolver, redactor *agent.Redactor, integrations *storage.IntegrationRepository, known map[string]tenant.Tier) *sessionCI {
	apiClient := netguard.Client(s.ToolTimeout, netguard.DefaultHosts)
	downloads := netguard.Client(s.ToolTimeout, githubapi.ArtifactDownloadHosts())
	creds := githubapi.NewCredentials(apiClient, resolver, redactor, nil)
	gh := githubapi.NewClient(apiClient, creds).WithDownloadClient(downloads)
	return &sessionCI{api: gh, policies: behaviorPolicies{integrations: integrations, known: known}}
}

// account returns the GitHub account granted for repo in the workspace
// policy; found is false when the repo has no grant.
func (r *sessionCI) account(ctx context.Context, ws, repo string) (account tenant.GitHubAccount, found bool, err error) {
	cfg, err := r.policies.RunPolicy(ctx, ws, "")
	if err != nil {
		return account, false, err
	}
	for name, grant := range cfg.Tools.Repos {
		if strings.EqualFold(name, repo) {
			account, found = cfg.Tools.Accounts[grant.Account]
			break
		}
	}
	return account, found, nil
}

// CISummary reads the CI state of a branch head for the CI notifier; any
// failure (no grant, branch unknown, GitHub unreadable) is an error.
func (r *sessionCI) CISummary(ctx context.Context, ws, repo, branch string) (behavior.SessionCISummary, error) {
	account, found, err := r.account(ctx, ws, repo)
	if err != nil {
		return behavior.SessionCISummary{}, err
	}
	if !found {
		return behavior.SessionCISummary{}, errors.New("no GitHub grant for repo")
	}
	sum, err := githubtools.BranchCI(ctx, r.api, ws, account, repo, branch)
	if err != nil {
		return behavior.SessionCISummary{}, err
	}
	return sessionCISummary(sum), nil
}

func sessionCISummary(sum githubtools.CISummary) behavior.SessionCISummary {
	out := behavior.SessionCISummary{
		HeadSHA: sum.HeadSHA, RunURL: sum.RunURL, Conclusion: sum.Conclusion,
		FailedTests: sum.FailedTests, FirstFailure: sum.FirstFailure, LogsUnavailable: sum.LogsUnavailable,
	}
	for _, c := range sum.Checks {
		out.Checks = append(out.Checks, behavior.SessionCICheck{Name: c.Name, Status: c.Status, Conclusion: c.Conclusion})
	}
	return out
}

func (r *sessionCI) SessionCI(ctx context.Context, ws, repo, branch string) (string, error) {
	account, found, err := r.account(ctx, ws, repo)
	if err != nil {
		return "", err
	}
	if !found {
		return msgSessionCIUnreadable, nil
	}
	sum, err := githubtools.BranchCI(ctx, r.api, ws, account, repo, branch)
	if errors.Is(err, githubtools.ErrBranchNotFound) {
		return behavior.MsgSessionCINoBranch, nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		log.Print("session ci: GitHub not read")
		return msgSessionCIUnreadable, nil
	}
	return behavior.RenderSessionCI(sessionCISummary(sum)), nil
}

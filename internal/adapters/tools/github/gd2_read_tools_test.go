package githubtools

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/LDKhangg/nexus-hub/internal/agent/tools"
	"github.com/LDKhangg/nexus-hub/internal/tenant"
)

// TC-22/TC-23 (REQ-7): exactly four GitHub reads are exposed at read tier;
// every call requires the policy-resolved repository and account.
func TestGD2ReadToolsRequireResolvedGrant(t *testing.T) {
	all := NewReadTools(nil)
	want := []string{"github_pr_view", "github_pr_checks", "github_pr_files", "github_issue_view"}
	if len(all) != len(want) {
		t.Fatalf("tools=%d", len(all))
	}
	for i, tl := range all {
		if tl.Spec().Name != want[i] || tl.Spec().Tier != tenant.TierRead {
			t.Errorf("spec=%+v", tl.Spec())
		}
		for _, tc := range []struct {
			name   string
			call   tools.Call
			code   string
			denied bool
		}{
			{"no grant", tools.Call{Input: json.RawMessage(`{"repo":"o/r","number":1}`)}, "repo_mismatch", true},
			{"wrong grant", tools.Call{Input: json.RawMessage(`{"repo":"o/r","number":1}`), Repo: &tenant.RepoGrant{Repo: "x/y"}, Account: &tenant.GitHubAccount{}}, "repo_mismatch", true},
			{"no account", tools.Call{Input: json.RawMessage(`{"repo":"o/r","number":1}`), Repo: &tenant.RepoGrant{Repo: "O/R"}}, "no_account", false},
			{"unknown input", tools.Call{Input: json.RawMessage(`{"repo":"o/r","number":1,"write":true}`), Repo: &tenant.RepoGrant{Repo: "o/r"}, Account: &tenant.GitHubAccount{}}, "invalid_input", false},
		} {
			_, err := tl.Run(context.Background(), tc.call)
			te, ok := err.(*tools.ToolError)
			if !ok || te.Code != tc.code || te.Denied != tc.denied {
				t.Errorf("%s/%s err=%#v", tl.Spec().Name, tc.name, err)
			}
		}
	}
}

package githubtools

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"strings"

	"github.com/LDKhangg/nexus-hub/internal/adapters/github"
	"github.com/LDKhangg/nexus-hub/internal/tenant"
)

// ErrBranchNotFound: the branch does not exist on GitHub (not pushed yet).
var ErrBranchNotFound = errors.New("githubtools: branch not found")

const (
	maxArtifactZipBytes = 20 << 20 // artifact zip as downloaded
	maxTestJSONBytes    = 20 << 20 // test.json after unzip
	maxFailedTests      = 20
	maxFailureLines     = 40
	maxFailureLineRunes = 300
	testJSONName        = "test.json"
)

// permsCI is permsRead plus read access to workflow runs and artifacts.
var permsCI = func() map[string]string {
	m := map[string]string{"actions": "read"}
	for k, v := range permsRead {
		m[k] = v
	}
	return m
}()

// CheckState is one check run of the branch head.
type CheckState struct {
	Name, Status, Conclusion string
}

// CISummary is the CI state of a branch head. FailedTests and FirstFailure
// are filled only when the latest workflow run failed and its test-logs
// artifact could be read. LogsUnavailable is set when that was needed and
// failed for any reason.
type CISummary struct {
	HeadSHA, RunURL, Conclusion string
	Checks                      []CheckState
	FailedTests                 []string
	FirstFailure                []string
	LogsUnavailable             bool
}

// rawAPI is the optional raw-download part of the GitHub client
// (*github.Client). Without it the artifact cannot be read.
type rawAPI interface {
	DoRaw(ctx context.Context, workspaceID string, account tenant.GitHubAccount, repo string, perms map[string]string, path string, limit int64) ([]byte, error)
}

// BranchCI reads the CI state of the head commit of branch. A branch GitHub
// does not know returns ErrBranchNotFound. Failure to read the test logs is
// not an error: it sets LogsUnavailable.
func BranchCI(ctx context.Context, api API, ws string, account tenant.GitHubAccount, repo, branch string) (CISummary, error) {
	var out CISummary
	if !tenant.ValidRepo(repo) || strings.TrimSpace(branch) == "" {
		return out, errors.New("githubtools: invalid repo or branch")
	}
	var commit struct {
		SHA string `json:"sha"`
	}
	err := api.Do(ctx, ws, account, repo, permsCI, "GET", "/repos/"+repo+"/commits/"+escapePath(branch), nil, &commit)
	if isNotFound(err) {
		return out, ErrBranchNotFound
	}
	if err != nil {
		return out, err
	}
	out.HeadSHA = commit.SHA
	var checks struct {
		CheckRuns []struct {
			Name       string  `json:"name"`
			Status     string  `json:"status"`
			Conclusion *string `json:"conclusion"`
		} `json:"check_runs"`
	}
	if err := api.Do(ctx, ws, account, repo, permsCI, "GET", fmt.Sprintf("/repos/%s/commits/%s/check-runs?per_page=100", repo, commit.SHA), nil, &checks); err != nil {
		return out, err
	}
	for _, r := range checks.CheckRuns {
		c := CheckState{Name: r.Name, Status: r.Status}
		if r.Conclusion != nil {
			c.Conclusion = *r.Conclusion
		}
		out.Checks = append(out.Checks, c)
	}
	var runs struct {
		WorkflowRuns []struct {
			ID         int64  `json:"id"`
			HTMLURL    string `json:"html_url"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		} `json:"workflow_runs"`
	}
	if err := api.Do(ctx, ws, account, repo, permsCI, "GET", fmt.Sprintf("/repos/%s/actions/runs?head_sha=%s&per_page=5", repo, commit.SHA), nil, &runs); err != nil {
		if isForbidden(err) {
			out.LogsUnavailable = true
			return out, nil
		}
		return out, err
	}
	if len(runs.WorkflowRuns) == 0 {
		return out, nil
	}
	run := runs.WorkflowRuns[0]
	out.RunURL = run.HTMLURL
	out.Conclusion = run.Conclusion
	if out.Conclusion == "" {
		out.Conclusion = run.Status
	}
	if run.Conclusion != "failure" && run.Conclusion != "timed_out" {
		return out, nil
	}
	failed, first, ok := testFailures(ctx, api, ws, account, repo, run.ID, commit.SHA)
	if !ok {
		out.LogsUnavailable = true
		return out, nil
	}
	out.FailedTests, out.FirstFailure = failed, first
	return out, nil
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

func apiCode(err error) string {
	var ge *github.GitHubError
	if errors.As(err, &ge) {
		return ge.Code
	}
	return ""
}

func isNotFound(err error) bool  { return apiCode(err) == "not_found" }
func isForbidden(err error) bool { c := apiCode(err); return c == "forbidden" || c == "unauthorized" }

// testFailures downloads the run's test-logs artifact and parses test.json.
// ok is false for any problem (no raw access, no artifact, too large, bad zip).
func testFailures(ctx context.Context, api API, ws string, account tenant.GitHubAccount, repo string, runID int64, sha string) (failed, first []string, ok bool) {
	raw, canRaw := api.(rawAPI)
	if !canRaw {
		return nil, nil, false
	}
	var list struct {
		Artifacts []struct {
			ID      int64  `json:"id"`
			Name    string `json:"name"`
			Expired bool   `json:"expired"`
		} `json:"artifacts"`
	}
	name := "test-logs-" + sha
	if err := api.Do(ctx, ws, account, repo, permsCI, "GET", fmt.Sprintf("/repos/%s/actions/runs/%d/artifacts?name=%s", repo, runID, url.QueryEscape(name)), nil, &list); err != nil {
		return nil, nil, false
	}
	var id int64
	for _, a := range list.Artifacts {
		if a.Name == name && !a.Expired {
			id = a.ID
			break
		}
	}
	if id == 0 {
		return nil, nil, false
	}
	data, err := raw.DoRaw(ctx, ws, account, repo, permsCI, fmt.Sprintf("/repos/%s/actions/artifacts/%d/zip", repo, id), maxArtifactZipBytes)
	if err != nil {
		return nil, nil, false
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, nil, false
	}
	for _, f := range zr.File {
		if path.Base(f.Name) != testJSONName || f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, nil, false
		}
		defer rc.Close()
		failed, first = parseTestJSON(io.LimitReader(rc, maxTestJSONBytes))
		return failed, first, true
	}
	return nil, nil, false
}

// parseTestJSON reads `go test -json` lines: the names of failed tests (at
// most maxFailedTests) and the last maxFailureLines output lines of the
// first test that failed. Lines that are not JSON are skipped.
func parseTestJSON(r io.Reader) (failed, first []string) {
	type event struct {
		Action, Package, Test, Output string
	}
	outputs := map[string][]string{}
	var firstKey string
	seen := map[string]bool{}
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		var e event
		if len(bytes.TrimSpace(line)) > 0 && json.Unmarshal(line, &e) == nil && e.Test != "" {
			key := e.Package + "\x00" + e.Test
			switch e.Action {
			case "output":
				lines := append(outputs[key], strings.TrimRight(e.Output, "\r\n"))
				if len(lines) > maxFailureLines {
					lines = lines[len(lines)-maxFailureLines:]
				}
				outputs[key] = lines
			case "fail":
				if !seen[key] {
					seen[key] = true
					if firstKey == "" {
						firstKey = key
					}
					if len(failed) < maxFailedTests {
						failed = append(failed, e.Test)
					}
				}
			}
		}
		if err != nil {
			break
		}
	}
	for _, l := range outputs[firstKey] {
		first = append(first, clipRunes(l, maxFailureLineRunes))
	}
	return failed, first
}

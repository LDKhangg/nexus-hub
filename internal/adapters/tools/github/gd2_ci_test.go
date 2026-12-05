package githubtools

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/LDKhangg/nexus-hub/internal/adapters/github"
	"github.com/LDKhangg/nexus-hub/internal/tenant"
)

const (
	hbSHA    = "abc123def4567890abc123def4567890abc123de"
	hbBranch = "nexus/session-1"
)

// hbRaw is a fakeAPI that also serves DoRaw (the artifact zip).
type hbRaw struct {
	*fakeAPI
	data     []byte
	err      error
	rawCalls []string
	limits   []int64
}

func (r *hbRaw) DoRaw(_ context.Context, _ string, _ tenant.GitHubAccount, _ string, _ map[string]string, path string, limit int64) ([]byte, error) {
	r.fakeAPI.mu.Lock()
	r.rawCalls = append(r.rawCalls, path)
	r.limits = append(r.limits, limit)
	r.fakeAPI.mu.Unlock()
	return r.data, r.err
}

func hbZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func hbEvent(action, pkg, test, output string) string {
	b, _ := json.Marshal(map[string]string{"Action": action, "Package": pkg, "Test": test, "Output": output})
	return string(b) + "\n"
}

// hbResp builds the API answers for one branch head and one workflow run.
func hbResp(runConclusion string, artifacts string) map[string]any {
	m := map[string]any{
		"GET /repos/o/r/commits/" + hbBranch: `{"sha":"` + hbSHA + `"}`,
		"GET /repos/o/r/commits/" + hbSHA + "/check-runs?per_page=100": `{"check_runs":[` +
			`{"name":"check","status":"completed","conclusion":"failure"},` +
			`{"name":"lint","status":"in_progress","conclusion":null}]}`,
		"GET /repos/o/r/actions/runs?head_sha=" + hbSHA + "&per_page=5": `{"workflow_runs":[{"id":7,"html_url":"https://github.com/o/r/actions/runs/7","status":"completed","conclusion":"` + runConclusion + `"}]}`,
	}
	if artifacts != "" {
		m["GET /repos/o/r/actions/runs/7/artifacts?name=test-logs-"+hbSHA] = artifacts
	}
	return m
}

const hbArtifactOK = `{"artifacts":[{"id":9,"name":"test-logs-` + hbSHA + `","expired":false}]}`

func hbCI(api API) (CISummary, error) {
	return BranchCI(context.Background(), api, "ws", account, "o/r", hbBranch)
}

// HB1
func TestHBBranchCIBranchNotFound(t *testing.T) {
	api := &fakeAPI{resp: map[string]any{}}
	_, err := hbCI(api)
	if !errors.Is(err, ErrBranchNotFound) {
		t.Fatalf("err=%v", err)
	}
}

// HB2, HB3, HB17
func TestHBBranchCISuccessRunNoArtifactFetch(t *testing.T) {
	api := &hbRaw{fakeAPI: &fakeAPI{resp: hbResp("success", "")}}
	sum, err := hbCI(api)
	if err != nil {
		t.Fatal(err)
	}
	if sum.HeadSHA != hbSHA || sum.Conclusion != "success" || sum.RunURL == "" || sum.LogsUnavailable || len(sum.FailedTests) != 0 {
		t.Fatalf("sum=%+v", sum)
	}
	if len(sum.Checks) != 2 || sum.Checks[0] != (CheckState{"check", "completed", "failure"}) || sum.Checks[1] != (CheckState{"lint", "in_progress", ""}) {
		t.Fatalf("checks=%+v", sum.Checks)
	}
	if api.count("GET /repos/o/r/actions/runs/7/artifacts") != 0 || len(api.rawCalls) != 0 {
		t.Fatalf("artifact fetched on success: api=%v raw=%v", api.calls, api.rawCalls)
	}
}

func TestHBBranchCINoWorkflowRuns(t *testing.T) {
	resp := hbResp("success", "")
	resp["GET /repos/o/r/actions/runs?head_sha="+hbSHA+"&per_page=5"] = `{"workflow_runs":[]}`
	sum, err := hbCI(&hbRaw{fakeAPI: &fakeAPI{resp: resp}})
	if err != nil {
		t.Fatal(err)
	}
	if sum.RunURL != "" || sum.Conclusion != "" || sum.LogsUnavailable || len(sum.Checks) != 2 {
		t.Fatalf("sum=%+v", sum)
	}
}

// HB4, HB5
func TestHBBranchCIFailedRunReadsTestJSON(t *testing.T) {
	for _, conclusion := range []string{"failure", "timed_out"} {
		t.Run(conclusion, func(t *testing.T) {
			testJSON := hbEvent("run", "p", "TestA", "") +
				hbEvent("output", "p", "TestA", "=== RUN TestA\n") +
				hbEvent("output", "p", "TestA", "a_test.go:10: boom\n") +
				hbEvent("fail", "p", "TestA", "") +
				hbEvent("pass", "p", "TestB", "") +
				hbEvent("fail", "p", "TestC", "")
			api := &hbRaw{fakeAPI: &fakeAPI{resp: hbResp(conclusion, hbArtifactOK)}, data: hbZip(t, map[string]string{"test.json": testJSON})}
			sum, err := hbCI(api)
			if err != nil {
				t.Fatal(err)
			}
			if sum.LogsUnavailable || strings.Join(sum.FailedTests, ",") != "TestA,TestC" {
				t.Fatalf("sum=%+v", sum)
			}
			if strings.Join(sum.FirstFailure, "|") != "=== RUN TestA|a_test.go:10: boom" {
				t.Fatalf("first=%q", sum.FirstFailure)
			}
			if len(api.rawCalls) != 1 || api.rawCalls[0] != "/repos/o/r/actions/artifacts/9/zip" || api.limits[0] != 20<<20 {
				t.Fatalf("raw=%v limits=%v", api.rawCalls, api.limits)
			}
			for _, c := range api.calls {
				if c.Perms["actions"] != "read" {
					t.Fatalf("call without actions:read: %+v", c)
				}
			}
		})
	}
}

// HB6
func TestHBBranchCICapsFailedTestNames(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 25; i++ {
		sb.WriteString(hbEvent("fail", "p", fmt.Sprintf("TestN%02d", i), ""))
	}
	api := &hbRaw{fakeAPI: &fakeAPI{resp: hbResp("failure", hbArtifactOK)}, data: hbZip(t, map[string]string{"test.json": sb.String()})}
	sum, err := hbCI(api)
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.FailedTests) != 20 || sum.FailedTests[0] != "TestN00" || sum.FailedTests[19] != "TestN19" {
		t.Fatalf("failed=%v", sum.FailedTests)
	}
}

// HB7
func TestHBBranchCICapsFailureLinesAndClipsLongLine(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 100; i++ {
		sb.WriteString(hbEvent("output", "p", "TestA", fmt.Sprintf("line %03d\n", i)))
	}
	long := strings.Repeat("é", 400)
	sb.WriteString(hbEvent("output", "p", "TestA", long+"\n"))
	sb.WriteString(hbEvent("fail", "p", "TestA", ""))
	api := &hbRaw{fakeAPI: &fakeAPI{resp: hbResp("failure", hbArtifactOK)}, data: hbZip(t, map[string]string{"test.json": sb.String()})}
	sum, err := hbCI(api)
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.FirstFailure) != 40 {
		t.Fatalf("lines=%d", len(sum.FirstFailure))
	}
	if sum.FirstFailure[0] != "line 061" || sum.FirstFailure[38] != "line 099" {
		t.Fatalf("window wrong: first=%q second-last=%q", sum.FirstFailure[0], sum.FirstFailure[38])
	}
	last := sum.FirstFailure[39]
	if !utf8.ValidString(last) || utf8.RuneCountInString(last) > 301 || utf8.RuneCountInString(last) < 250 {
		t.Fatalf("long line not clipped to ~300 runes: %d runes valid=%v", utf8.RuneCountInString(last), utf8.ValidString(last))
	}
}

// HB8
func TestHBBranchCIFirstFailureIsFirstByOrder(t *testing.T) {
	testJSON := hbEvent("output", "p", "TestZ", "z-output\n") + hbEvent("output", "p", "TestA", "a-output\n") +
		hbEvent("fail", "p", "TestZ", "") + hbEvent("fail", "p", "TestA", "")
	api := &hbRaw{fakeAPI: &fakeAPI{resp: hbResp("failure", hbArtifactOK)}, data: hbZip(t, map[string]string{"test.json": testJSON})}
	sum, err := hbCI(api)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(sum.FailedTests, ",") != "TestZ,TestA" || strings.Join(sum.FirstFailure, "|") != "z-output" {
		t.Fatalf("sum=%+v", sum)
	}
}

// HB9
func TestHBBranchCITestJSONInSubdirAndGarbageLines(t *testing.T) {
	testJSON := "not json at all\n" + "{broken\n" + hbEvent("output", "p", "TestA", "x\n") + hbEvent("fail", "p", "TestA", "") + "\n"
	api := &hbRaw{fakeAPI: &fakeAPI{resp: hbResp("failure", hbArtifactOK)}, data: hbZip(t, map[string]string{"logs/other.txt": "hi", "logs/test.json": testJSON})}
	sum, err := hbCI(api)
	if err != nil {
		t.Fatal(err)
	}
	if sum.LogsUnavailable || strings.Join(sum.FailedTests, ",") != "TestA" {
		t.Fatalf("sum=%+v", sum)
	}
}

// HB10-HB16: every way the logs cannot be read keeps the checks.
func TestHBBranchCILogsUnavailable(t *testing.T) {
	forbidden := &github.GitHubError{Code: "forbidden"}
	cases := []struct {
		name string
		make func(t *testing.T) API
	}{
		{"zip too large", func(t *testing.T) API {
			return &hbRaw{fakeAPI: &fakeAPI{resp: hbResp("failure", hbArtifactOK)}, err: &github.GitHubError{Code: "too_large"}}
		}},
		{"no test.json", func(t *testing.T) API {
			return &hbRaw{fakeAPI: &fakeAPI{resp: hbResp("failure", hbArtifactOK)}, data: hbZip(t, map[string]string{"other.txt": "x"})}
		}},
		{"corrupt zip", func(t *testing.T) API {
			return &hbRaw{fakeAPI: &fakeAPI{resp: hbResp("failure", hbArtifactOK)}, data: []byte("PK not really a zip")}
		}},
		{"expired artifact", func(t *testing.T) API {
			return &hbRaw{fakeAPI: &fakeAPI{resp: hbResp("failure", `{"artifacts":[{"id":9,"name":"test-logs-`+hbSHA+`","expired":true}]}`)}}
		}},
		{"wrong artifact name", func(t *testing.T) API {
			return &hbRaw{fakeAPI: &fakeAPI{resp: hbResp("failure", `{"artifacts":[{"id":9,"name":"test-logs-other","expired":false}]}`)}}
		}},
		{"no artifacts", func(t *testing.T) API {
			return &hbRaw{fakeAPI: &fakeAPI{resp: hbResp("failure", `{"artifacts":[]}`)}}
		}},
		{"403 on artifacts", func(t *testing.T) API {
			return &hbRaw{fakeAPI: &fakeAPI{resp: hbResp("failure", "")}}
		}},
		{"api without DoRaw", func(t *testing.T) API {
			return &fakeAPI{resp: hbResp("failure", hbArtifactOK)}
		}},
		{"403 on runs", func(t *testing.T) API {
			r := hbResp("failure", "")
			r["GET /repos/o/r/actions/runs?head_sha="+hbSHA+"&per_page=5"] = forbidden
			return &hbRaw{fakeAPI: &fakeAPI{resp: r}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := tc.make(t)
			if tc.name == "403 on artifacts" {
				api.(*hbRaw).fakeAPI.resp["GET /repos/o/r/actions/runs/7/artifacts?name=test-logs-"+hbSHA] = forbidden
			}
			sum, err := hbCI(api)
			if err != nil {
				t.Fatalf("err=%v", err)
			}
			if !sum.LogsUnavailable || len(sum.Checks) != 2 || sum.HeadSHA != hbSHA || len(sum.FailedTests) != 0 {
				t.Fatalf("sum=%+v", sum)
			}
		})
	}
}

// HB18
func TestHBBranchCIRejectsBadInputAndEscapesBranch(t *testing.T) {
	api := &fakeAPI{resp: map[string]any{}}
	for _, tc := range []struct{ repo, branch string }{{"bad", hbBranch}, {"o/r", ""}, {"o/r", "   "}} {
		if _, err := BranchCI(context.Background(), api, "ws", account, tc.repo, tc.branch); err == nil || errors.Is(err, ErrBranchNotFound) {
			t.Fatalf("%+v err=%v", tc, err)
		}
	}
	if len(api.calls) != 0 {
		t.Fatalf("api called for bad input: %+v", api.calls)
	}
	_, _ = BranchCI(context.Background(), api, "ws", account, "o/r", "a/b c?x#y")
	if len(api.calls) != 1 || api.calls[0].Path != "/repos/o/r/commits/a/b%20c%3Fx%23y" {
		t.Fatalf("calls=%+v", api.calls)
	}
}

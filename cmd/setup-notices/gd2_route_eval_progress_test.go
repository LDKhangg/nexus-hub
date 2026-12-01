package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/LDKhangg/nexus-hub/internal/behavior"
)

// TC-34 (REQ-10): route-eval accepts "progress" as an expectation and matches
// it only on the progress intent, never on any other work or answer route.
func TestGD2RouteEvalProgressIsStrict(t *testing.T) {
	for _, tc := range []struct {
		name string
		res  behavior.RouteEvalResult
		want bool
	}{
		{"progress intent", behavior.RouteEvalResult{Route: "answer", Tier: "none", Intent: "progress"}, true},
		{"plain answer", behavior.RouteEvalResult{Route: "answer", Tier: "none", Intent: "answer"}, false},
		{"clarify", behavior.RouteEvalResult{Route: "answer", Tier: "none", Intent: "clarify"}, false},
		{"work", behavior.RouteEvalResult{Route: "work", Tier: "work", Intent: "work"}, false},
		{"start work", behavior.RouteEvalResult{Route: "work", Tier: "work", Intent: "start_work"}, false},
		{"deep", behavior.RouteEvalResult{Route: "deep", Tier: "deep", Intent: "deep"}, false},
		{"router failure", behavior.RouteEvalResult{Route: "work_fallback", Tier: "work", Intent: "work", RouterError: "decode"}, false},
		{"progress with router error", behavior.RouteEvalResult{Route: "answer", Intent: "progress", RouterError: "decode"}, false},
	} {
		if got := routeMatches("progress", tc.res); got != tc.want {
			t.Errorf("%s: routeMatches=%v want %v", tc.name, got, tc.want)
		}
	}
	// Progress is no longer accepted as a "work" answer.
	if routeMatches("work", behavior.RouteEvalResult{Route: "answer", Tier: "none", Intent: "progress"}) {
		t.Error("a progress route matched expected work")
	}
}

// TC-34 (REQ-10): the built-in set and the shipped Vietnamese case file both
// carry progress expectations and parse with their history kinds.
func TestGD2RouteEvalProgressCases(t *testing.T) {
	found := false
	for _, c := range defaultRouteEvalCases {
		if c.expected == "progress" && c.text == "WF-12 chạy tới đâu rồi?" {
			found = true
		}
		if c.expected == "work" && c.text == "WF-12 chạy tới đâu rồi?" {
			t.Fatal("built-in case still expects work for a progress question")
		}
	}
	if !found {
		t.Fatal("built-in set has no progress case")
	}

	inputs, err := readRouteEvalInputs(filepath.Join("..", "..", "examples", "assistant", "route-cases-vi.txt"))
	if err != nil {
		t.Fatal(err)
	}
	progress := map[string]string{}
	for _, in := range inputs {
		if in.expected == "progress" {
			progress[in.text] = in.history
		}
	}
	if history, ok := progress["wf 12 tới đâu rồi"]; !ok || history != "wf1" {
		t.Fatalf("progress cases=%v", progress)
	}
	if _, ok := progress["có việc nào đang chạy không"]; !ok {
		t.Fatalf("missing no-WF progress case: %v", progress)
	}
	for text := range progress {
		if text == "" {
			t.Fatal("empty progress case text")
		}
	}

	path := filepath.Join(t.TempDir(), "cases.txt")
	if err := os.WriteFile(path, []byte("progress|wf1|wf 12 tới đâu rồi\nPROGRESS|task đó xong chưa\nprogres|x\n"), 0o600); err == nil {
		if _, err := readRouteEvalInputs(path); err == nil {
			t.Fatal("misspelled expectation accepted")
		}
	}
	if err := os.WriteFile(path, []byte("PROGRESS|task đó xong chưa\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readRouteEvalInputs(path)
	if err != nil || len(got) != 1 || got[0].expected != "progress" || got[0].text != "task đó xong chưa" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

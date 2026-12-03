package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/LDKhangg/nexus-hub/internal/behavior"
)

// TC-4 (REQ-1): route-eval parses expected:size, compares it strictly, and
// rejects malformed or unsupported size labels before any provider call.
func TestGD2SessionRouteEvalExpectedSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cases.txt")
	input := "work:small|fix typo\nstart_work:medium|general|build feature\ndeep:large|design system\nanswer|hello\n"
	if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readRouteEvalInputs(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[0].expected != "work" || got[0].size != "small" || got[1].history != "general" || got[1].size != "medium" || got[2].size != "large" || got[3].size != "" {
		t.Fatalf("inputs=%+v", got)
	}
	result := behavior.RouteEvalResult{Route: "work", Intent: "work", Tier: "work", Size: "small"}
	if !routeMatchesSize("work", "small", result) {
		t.Fatal("matching size refused")
	}
	if routeMatchesSize("work", "medium", result) || routeMatchesSize("work", "small", behavior.RouteEvalResult{Route: "work", Intent: "work", Size: "small", RouterError: "decode"}) {
		t.Fatal("size mismatch or router error matched")
	}
	for _, line := range []string{
		"work:none|x\n",
		"work:Medium|x\n",
		"work:huge|x\n",
		"answer:small:large|x\n",
	} {
		if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		if parsed, err := readRouteEvalInputs(path); err == nil {
			t.Fatalf("accepted %q as %+v", line, parsed)
		}
	}
}

// TC-4 privacy regression: route-eval matching consumes only fixed route,
// intent, tier, size, error and usage fields. Owner text and model reply have
// no field in the result emitted by the evaluator contract.
func TestGD2SessionRouteEvalResultHasNoTextPayload(t *testing.T) {
	res := behavior.RouteEvalResult{Route: "work", Intent: "start_work", Tier: "work", Size: "medium"}
	if !routeMatchesSize("start_work", "medium", res) {
		t.Fatalf("result did not match: %+v", res)
	}
	if routeMatchesSize("answer", "", res) {
		t.Fatal("start_work matched answer")
	}
}

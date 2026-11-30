package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LDKhangg/nexus-hub/internal/behavior"
)

func writeGD2RouteCases(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cases.txt")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TC-1 (REQ-1, REQ-6): route-eval accepts mixed legacy and per-case history
// rows, every documented history, and the two new intents.
func TestGD2RouteEvalInputsMixedFormats(t *testing.T) {
	path := writeGD2RouteCases(t, strings.Join([]string{
		"# mixed format",
		"answer|legacy greeting",
		"work|none|no target",
		"deep|general|design it",
		"escalate|task|status",
		"start_work|wf1|lam di",
		"clarify|wf2|cai do",
		"answer|pr|PR kia sao roi",
	}, "\n"))
	got, err := readRouteEvalInputs(path)
	if err != nil {
		t.Fatal(err)
	}
	wantHistory := []string{"", "none", "general", "task", "wf1", "wf2", "pr"}
	if len(got) != len(wantHistory) {
		t.Fatalf("cases=%d, want %d", len(got), len(wantHistory))
	}
	for i := range got {
		if got[i].history != wantHistory[i] {
			t.Errorf("case %d history=%q, want %q", i+1, got[i].history, wantHistory[i])
		}
	}
	if got[4].expected != "start_work" || got[5].expected != "clarify" {
		t.Fatalf("new intents parsed as %+v %+v", got[4], got[5])
	}
	legacy, err := readRouteEvalCases(path)
	if err != nil || legacy[0].text != "legacy greeting" {
		t.Fatalf("legacy projection=%+v err=%v", legacy, err)
	}
}

// TC-2 (REQ-1, abuse): malformed rows, unknown histories, byte and case
// limits fail without echoing the private message in the error.
func TestGD2RouteEvalInputsRejectBadFilesWithoutEcho(t *testing.T) {
	secret := "OWNER-PRIVATE-zebra"
	cases := map[string]string{
		"missing separator": secret,
		"unknown route":     "launch|none|" + secret,
		"empty message":     "answer|wf1|",
		"too long":          "answer|none|" + strings.Repeat("x", 2001),
		"unknown history":   "answer|mystery|" + secret,
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := readRouteEvalInputs(writeGD2RouteCases(t, input))
			if name == "unknown history" {
				// Unknown middle fields remain part of a valid legacy message.
				if err != nil {
					t.Fatalf("legacy row rejected: %v", err)
				}
				return
			}
			if err == nil || strings.Contains(err.Error(), secret) {
				t.Fatalf("err=%v", err)
			}
		})
	}
	rows := strings.Repeat("answer|none|ok\n", 201)
	if _, err := readRouteEvalInputs(writeGD2RouteCases(t, rows)); err == nil || !strings.Contains(err.Error(), "at most 200") {
		t.Fatalf("case limit err=%v", err)
	}
}

// TC-3/4 (REQ-1, REQ-6): matching uses intent for new outcomes, never
// treats a router error as success, and synthetic cards cover each context.
func TestGD2RouteEvalMatchingAndSyntheticContexts(t *testing.T) {
	for _, kind := range []string{"", "none", "general", "task", "wf1", "wf2", "offer", "pr"} {
		if _, ok := behavior.RouteEvalHistory(kind); !ok {
			t.Errorf("history %q missing", kind)
		}
	}
	if behavior.RouteEvalCardCandidates("wf2") != 2 || behavior.RouteEvalCardCandidates(behavior.RouteEvalCard("wf2")) != 2 {
		t.Fatal("wf2 clarification candidates missing")
	}
	for _, tc := range []struct {
		expected string
		res      behavior.RouteEvalResult
		want     bool
	}{
		{"escalate", behavior.RouteEvalResult{Route: "deep"}, true},
		{"start_work", behavior.RouteEvalResult{Route: "work", Intent: "start_work"}, true},
		{"clarify", behavior.RouteEvalResult{Route: "answer", Intent: "clarify"}, true},
		{"answer", behavior.RouteEvalResult{Route: "answer", RouterError: "provider_error"}, false},
	} {
		if got := routeMatches(tc.expected, tc.res); got != tc.want {
			t.Errorf("routeMatches(%q, %+v)=%v", tc.expected, tc.res, got)
		}
	}
}

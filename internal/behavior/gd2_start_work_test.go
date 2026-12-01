package behavior

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func gd2WireApprovals(e *b2Env) *p4Approvals {
	ap := newP4Approvals()
	e.w.d.Approvals = ap
	return ap
}

func gd2OnlyApproval(t *testing.T, s *p4Approvals) Approval {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.byNonce) != 1 {
		t.Fatalf("approvals=%d", len(s.byNonce))
	}
	for _, a := range s.byNonce {
		return *a
	}
	panic("unreachable")
}

func TestGD2ExplicitTargetMatrix(t *testing.T) {
	repos := []string{"acme/api", "acme/web"}
	cases := []struct {
		name, text, task, repo string
		ok                     bool
	}{
		{"custom task", "làm FC-6583 nhé", "FC-6583", "", true},
		{"task url", "xem https://app.clickup.com/t/900/86link.", "86link", "", true},
		{"clickup id", "làm 86abc1", "86abc1", "", true},
		{"full repo case insensitive", "sửa ACME/API", "", "acme/api", true},
		{"unique repo part", "deploy api ngay", "", "acme/api", true},
		{"repo punctuation boundary", "(acme/web),", "", "acme/web", true},
		{"bare number", "ticket 123456", "", "", false},
		{"short task", "task 86abc", "", "", false},
		{"repo substring", "sửa xacme/apix", "", "", false},
		{"repo typo", "sửa acme/ap", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task, repo, ok := explicitTarget(tc.text, repos)
			if task != tc.task || repo != tc.repo || ok != tc.ok {
				t.Fatalf("got task=%q repo=%q ok=%v", task, repo, ok)
			}
		})
	}
	if task, repo, ok := explicitTarget("sửa api", []string{"acme/api", "other/api"}); ok || task != "" || repo != "" {
		t.Fatalf("ambiguous part matched task=%q repo=%q", task, repo)
	}
}

func TestGD2StartWorkRepoOnlyAndMissingTarget(t *testing.T) {
	e := newB2Env("acme/api")
	tt := e.turn(0)
	tt.ownerText = "hãy sửa API"
	m, text, isErr := e.startTool(tt, map[string]any{"request": "fix tests", "repo": "ACME/API"})
	if isErr || m["status"] != "started" || m["workflow"] != "WF-41" {
		t.Fatalf("repo-only result=%q", text)
	}
	requests := e.st.started()
	if len(requests) != 1 || requests[0].Repo != "acme/api" || requests[0].TaskRef != "" || requests[0].ClickUpTaskID != "" {
		t.Fatalf("requests=%+v", requests)
	}
	if len(e.links.calls) != 0 {
		t.Fatalf("repo-only resolved ClickUp: %v", e.links.calls)
	}
	e2 := newB2Env("acme/api")
	if m, _, isErr := e2.startTool(e2.turn(0), map[string]any{"request": "fix tests"}); isErr || m["status"] != "task_required" || e2.st.callCount() != 0 {
		t.Fatalf("missing target=%v err=%v calls=%d", m, isErr, e2.st.callCount())
	}
}

func TestGD2StartWorkInferredTargetProposesBoundedConfirmation(t *testing.T) {
	e := newB2Env("acme/api")
	ap := gd2WireApprovals(e)
	tt := e.turn(0)
	tt.ownerText = "làm việc này giúp mình"
	request := strings.Repeat("x", 250)
	m, text, isErr := e.startTool(tt, map[string]any{"request": request, "task": "FC-6583", "repo": "acme/api"})
	if isErr || m["status"] != "proposed" || e.st.callCount() != 0 {
		t.Fatalf("result=%q calls=%d", text, e.st.callCount())
	}
	msg := e.m.last(t)
	wantText := "Em hiểu: " + strings.Repeat("x", 199) + "… — FC-6583"
	if msg.Text != wantText {
		t.Fatalf("confirmation=%q", msg.Text)
	}
	if len(msg.Buttons) != 1 || len(msg.Buttons[0]) != 2 || msg.Buttons[0][0].Text != "Làm" || msg.Buttons[0][1].Text != "Huỷ" {
		t.Fatalf("buttons=%+v", msg.Buttons)
	}
	a := gd2OnlyApproval(t, ap)
	var payload assistantPayload
	if a.Action != assistantStartWorkAction || json.Unmarshal(a.Payload, &payload) != nil || payload.Request != request || payload.Task != "FC-6583" || payload.Repo != "acme/api" || payload.ChatID != b1Chat {
		t.Fatalf("approval action=%q payload=%+v", a.Action, payload)
	}
}

// R1 regression: inferred-start confirmation redacts secrets while the
// approval keeps the original request needed to start the workflow.
func TestGD2StartWorkProposalRedactsSecretAndPreservesRequest(t *testing.T) {
	e := newB2Env("acme/api")
	ap := gd2WireApprovals(e)
	tt := e.turn(0)
	tt.ownerText = "làm việc này giúp mình"
	secret := "ghp_abcdefghijklmnopqrstuvwxyz123456"
	request := "fix login with " + secret
	m, text, isErr := e.startTool(tt, map[string]any{"request": request, "repo": "acme/api"})
	if isErr || m["status"] != "proposed" || e.st.callCount() != 0 {
		t.Fatalf("result=%q calls=%d", text, e.st.callCount())
	}
	confirmation := e.m.last(t).Text
	if !strings.HasPrefix(confirmation, "Em hiểu: ") || !strings.HasSuffix(confirmation, " — acme/api") || strings.Contains(confirmation, secret) || !strings.Contains(confirmation, "[REDACTED]") {
		t.Fatalf("confirmation=%q", confirmation)
	}
	a := gd2OnlyApproval(t, ap)
	var payload assistantPayload
	if json.Unmarshal(a.Payload, &payload) != nil || payload.Request != request || payload.Repo != "acme/api" {
		t.Fatalf("approval payload=%+v", payload)
	}
}

func TestGD2StartWorkApprovalStartsExactlyOnce(t *testing.T) {
	e := newB2Env("acme/api")
	ap := gd2WireApprovals(e)
	tt := e.turn(0)
	tt.ownerText = "làm việc này"
	if m, _, _ := e.startTool(tt, map[string]any{"request": "fix tests", "repo": "acme/api"}); m["status"] != "proposed" {
		t.Fatalf("proposal=%v", m)
	}
	a := gd2OnlyApproval(t, ap)
	u := e.update("", "", 0, 8001)
	u.Kind = UpdateCallback
	var wg sync.WaitGroup
	wg.Add(2)
	for i := 0; i < 2; i++ {
		go func() {
			defer wg.Done()
			e.w.assistantCallback(context.Background(), u, tt.to, CallbackData{Kind: CallbackApprove}, a, "owner", "corr")
		}()
	}
	wg.Wait()
	if e.st.callCount() != 1 || ap.decideCount() != 2 {
		t.Fatalf("starts=%d decisions=%d", e.st.callCount(), ap.decideCount())
	}
	requests := e.st.started()
	if len(requests) != 1 || requests[0].Repo != "acme/api" || requests[0].UpdateID != 8001 {
		t.Fatalf("requests=%+v", requests)
	}
}

func TestGD2StartWorkRejectExpiryStaleAndInvalidPayloads(t *testing.T) {
	proposal := func(t *testing.T) (*b2Env, *p4Approvals, *assistantToolTurn, Approval) {
		t.Helper()
		e := newB2Env("acme/api")
		ap := gd2WireApprovals(e)
		tt := e.turn(0)
		tt.ownerText = "làm việc này"
		e.startTool(tt, map[string]any{"request": "fix tests", "repo": "acme/api"})
		return e, ap, tt, gd2OnlyApproval(t, ap)
	}
	t.Run("reject", func(t *testing.T) {
		e, ap, tt, a := proposal(t)
		u := e.update("", "", 0, 8002)
		text, code, remove := e.w.assistantCallback(context.Background(), u, tt.to, CallbackData{Kind: CallbackReject}, a, "owner", "corr")
		if text != msgAssistantCancelled || code != "" || !remove || e.st.callCount() != 0 || ap.decideCount() != 1 {
			t.Fatalf("text=%q code=%q remove=%v starts=%d", text, code, remove, e.st.callCount())
		}
	})
	t.Run("expired", func(t *testing.T) {
		e, _, tt, a := proposal(t)
		e.w.now = func() time.Time { return a.ExpiresAt.Add(time.Second) }
		u := e.update("", "", 0, 8003)
		_, code, _ := e.w.assistantCallback(context.Background(), u, tt.to, CallbackData{Kind: CallbackApprove}, a, "owner", "corr")
		if code != "stale" || e.st.callCount() != 0 {
			t.Fatalf("code=%q starts=%d", code, e.st.callCount())
		}
	})
	t.Run("wrong chat", func(t *testing.T) {
		e, _, tt, a := proposal(t)
		u := e.update("", "", 0, 8004)
		u.ChatID++
		_, code, _ := e.w.assistantCallback(context.Background(), u, tt.to, CallbackData{Kind: CallbackApprove}, a, "owner", "corr")
		if code != "stale" || e.st.callCount() != 0 {
			t.Fatalf("code=%q starts=%d", code, e.st.callCount())
		}
	})
	t.Run("repo removed", func(t *testing.T) {
		e, _, tt, a := proposal(t)
		e.repos.repos = nil
		u := e.update("", "", 0, 8005)
		_, code, _ := e.w.assistantCallback(context.Background(), u, tt.to, CallbackData{Kind: CallbackApprove}, a, "owner", "corr")
		if code != planStatusRepoUnknown || e.st.callCount() != 0 {
			t.Fatalf("code=%q starts=%d", code, e.st.callCount())
		}
	})
	for name, payload := range map[string]assistantPayload{
		"path task":    {ChatID: b1Chat, Request: "fix", Task: "../etc/passwd"},
		"empty target": {ChatID: b1Chat, Request: "fix"},
		"huge request": {ChatID: b1Chat, Request: strings.Repeat("é", maxLocalInstructionRunes+1), Repo: "acme/api"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newB2Env("acme/api")
			gd2WireApprovals(e)
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			a := Approval{Action: assistantStartWorkAction, Payload: raw, Nonce: "missing"}
			u := e.update("", "", 0, 8006)
			_, code, _ := e.w.assistantCallback(context.Background(), u, ChatRef{WorkspaceID: p4WS, ChatID: b1Chat}, CallbackData{Kind: CallbackApprove}, a, "owner", "corr")
			if code != NoteBadCallback || e.st.callCount() != 0 {
				t.Fatalf("code=%q starts=%d", code, e.st.callCount())
			}
		})
	}
}

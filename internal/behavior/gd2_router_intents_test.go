package behavior

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/LDKhangg/nexus-hub/internal/domain"
)

// TC-14/15 (REQ-5, REQ-6): route-eval sends the exact live card prefix and
// accepts every valid intent combination plus legacy output.
func TestGD2RouterIntentsAndExactCardInput(t *testing.T) {
	valid := []struct {
		raw        string
		candidates int
		route      string
		intent     string
	}{
		{`{"route":"answer","reply":"xin chao","tier":"none","intent":"answer"}`, 0, routeAnswer, routeAnswer},
		{`{"route":"answer","reply":"WF-1 hay WF-2?","tier":"none","intent":"clarify"}`, 2, routeAnswer, routeClarify},
		{`{"route":"escalate","reply":"","tier":"work","intent":"work"}`, 0, routeWork, routeWork},
		{`{"route":"escalate","reply":"","tier":"work","intent":"start_work"}`, 0, routeWork, routeStartWork},
		{`{"route":"escalate","reply":"","tier":"deep","intent":"deep"}`, 0, routeDeep, routeDeep},
		{`{"route":"escalate","reply":"ignored","tier":"work"}`, 0, routeWork, routeWork},
	}
	for _, tc := range valid {
		d, err := parseRouterDecisionWithCandidates(json.RawMessage(tc.raw), tc.candidates)
		if err != nil || d.route != tc.route || d.intent != tc.intent {
			t.Errorf("raw=%s decision=%+v err=%v", tc.raw, d, err)
		}
	}

	card := "open: WF-21 Fix login (running); last: WF-21"
	m := &p6aModel{json: []p6aJSONStep{{resp: p6aRouter(valid[0].raw)}}}
	res := EvaluateRouteWithCard(context.Background(), m, p6aFast, nil, card, "chao em")
	if res.Route != routeAnswer || len(m.jsonReqs) != 1 {
		t.Fatalf("result=%+v requests=%d", res, len(m.jsonReqs))
	}
	last := m.jsonReqs[0].Messages[len(m.jsonReqs[0].Messages)-1].Text
	if last != "[Recent state] "+card+"\nchao em" {
		t.Fatalf("router input=%q", last)
	}
}

// TC-16 (REQ-6, abuse): inconsistent intent/route pairs, clarification with
// too few candidates, malformed replies, and trailing data fail closed.
func TestGD2RouterRejectsInvalidIntentMatrix(t *testing.T) {
	long := strings.Repeat("é", assistantRouterMaxReplyRunes+1)
	bad := []struct {
		raw        string
		candidates int
		code       string
	}{
		{`{"route":"answer","reply":"x","tier":"none","intent":"work"}`, 0, routerErrBadIntent},
		{`{"route":"escalate","reply":"","tier":"work","intent":"answer"}`, 0, routerErrBadIntent},
		{`{"route":"escalate","reply":"","tier":"deep","intent":"start_work"}`, 0, routerErrBadIntent},
		{`{"route":"answer","reply":"which?","tier":"none","intent":"clarify"}`, 1, routerErrBadIntent},
		{`{"route":"answer","reply":" ","tier":"none","intent":"answer"}`, 0, routerErrEmptyReply},
		{`{"route":"answer","reply":"` + long + `","tier":"none","intent":"answer"}`, 0, routerErrReplyTooLong},
		{`{"route":"answer","reply":"x","tier":"none","intent":"answer"} {}`, 0, routerErrTrailing},
	}
	for _, tc := range bad {
		_, err := parseRouterDecisionWithCandidates(json.RawMessage(tc.raw), tc.candidates)
		if routerErrorCode(err) != tc.code {
			t.Errorf("code=%q, want %q for %s", routerErrorCode(err), tc.code, tc.raw)
		}
	}
	if utf8.RuneCountInString(long) != assistantRouterMaxReplyRunes+1 {
		t.Fatal("test boundary is not rune based")
	}
}

// TC-17/18 (REQ-5, REQ-6): clarify returns the fast reply, start_work adds
// only the fixed hub hint, and router failures always escalate upward.
func TestGD2RouterLiveIntentOutcomes(t *testing.T) {
	t.Run("clarify", func(t *testing.T) {
		m := &p6aModel{json: []p6aJSONStep{{resp: p6aRouter(`{"route":"answer","reply":"WF-21 hay WF-22?","tier":"none","intent":"clarify"}`)}}}
		res := EvaluateRouteWithCard(context.Background(), m, p6aFast, nil, RouteEvalCard("wf2"), "cai do")
		if res.Route != routeAnswer || res.Intent != routeClarify || len(m.toolReqs) != 0 {
			t.Fatalf("result=%+v tools=%d", res, len(m.toolReqs))
		}
	})
	t.Run("start work", func(t *testing.T) {
		m := &p6aModel{json: []p6aJSONStep{{resp: p6aRouter(`{"route":"escalate","reply":"","tier":"work","intent":"start_work"}`)}}}
		e := p6aEnv(m)
		res, err := e.w.converse(context.Background(), p6aJob("lam task FC-123", 0, ""))
		if err != nil || res.route != routeStartWork || len(m.toolReqs) != 1 {
			t.Fatalf("result=%+v err=%v tools=%d", res, err, len(m.toolReqs))
		}
		owner := m.toolReqs[0].Turns[len(m.toolReqs[0].Turns)-1].Text
		if !strings.HasPrefix(owner, "size: medium\n[Hub hint] The owner asks for work to be started; use start_task if the target is clear.\n") || !strings.HasSuffix(owner, "lam task FC-123") {
			t.Fatalf("owner turn=%q", owner)
		}
	})
	t.Run("failure upward", func(t *testing.T) {
		m := &p6aModel{json: []p6aJSONStep{{err: errors.New("secret provider detail")}}}
		e := p6aEnv(m)
		res, err := e.w.converse(context.Background(), p6aJob("xin chao", 0, ""))
		if err != nil || res.route != routeWorkFallback || res.model != p6aWork || res.routerError != routerErrProvider || len(m.toolReqs) != 1 {
			t.Fatalf("result=%+v err=%v tools=%d", res, err, len(m.toolReqs))
		}
	})
}

var _ domain.JSONProvider = (*p6aModel)(nil)

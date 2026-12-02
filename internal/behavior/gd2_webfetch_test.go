package behavior

import (
	"context"
	"strings"
	"testing"

	"github.com/LDKhangg/nexus-hub/internal/domain"
)

// TC-18..TC-21 (REQ-6): work/deep turns use bounded server fetch, continue a
// pause turn without running local tools, and force a tool-free final answer.
func TestGD2ToolLoopWebFetchAndContinuation(t *testing.T) {
	m := &p6aModel{tools: []*domain.ToolResponse{
		{Text: "fetching", Stop: domain.StopPauseTurn, Continuation: []string{"opaque"}, ServerToolUses: 1},
		{Text: "final", Stop: domain.StopEndTurn, ServerToolUses: 2},
	}}
	e := p6aEnv(m)
	res, err := e.w.toolLoop(context.Background(), m, p6aJob("read https://example.test", 0, assistantTierWork), nil, "read https://example.test", p6aWork)
	if err != nil || res.text != "final" || res.fetches != 3 || res.steps != 2 || res.toolCalls != 0 {
		t.Fatalf("result=%+v err=%v", res, err)
	}
	if len(m.toolReqs) != 2 {
		t.Fatalf("requests=%d", len(m.toolReqs))
	}
	for i, req := range m.toolReqs {
		if req.WebFetch == nil || req.WebFetch.MaxUses != 3 || req.WebFetch.MaxContentTokens != 8000 || strings.Join(req.WebFetch.BlockedDomains, ",") != "github.com,app.clickup.com" {
			t.Fatalf("request %d web_fetch=%+v", i, req.WebFetch)
		}
	}
	lastTurns := m.toolReqs[1].Turns
	if len(lastTurns) != 2 || lastTurns[1].Role != domain.AIRole || lastTurns[1].Raw == nil {
		t.Fatalf("continuation turns=%+v", lastTurns)
	}

	t.Run("last step forces final without fetch or tools", func(t *testing.T) {
		responses := make([]*domain.ToolResponse, assistantMaxSteps)
		for i := range responses {
			responses[i] = &domain.ToolResponse{Stop: domain.StopPauseTurn, Continuation: []string{"opaque"}}
		}
		m := &p6aModel{tools: responses}
		e := p6aEnv(m)
		_, _ = e.w.toolLoop(context.Background(), m, p6aJob("x", 0, assistantTierDeep), nil, "x", p6aDeep)
		last := m.toolReqs[len(m.toolReqs)-1]
		if last.WebFetch != nil || len(last.Tools) != 0 {
			t.Fatalf("last request fetch=%+v tools=%d", last.WebFetch, len(last.Tools))
		}
	})
}

package behavior

import (
	"context"
	"strings"
	"testing"

	"github.com/LDKhangg/nexus-hub/internal/domain"
)

// TC-5/6 (REQ-2): estimated cost sums final and router usage, rounds to six
// decimals, and remains metadata-only. Nil or unknown pricing returns zero.
func TestGD2AssistantEstimatedTurnCost(t *testing.T) {
	logs := p6aCaptureLog(t)
	m := &p6aModel{json: []p6aJSONStep{{resp: p6aRouter(`{"route":"escalate","reply":"","tier":"work","intent":"work"}`)}}}
	e := p6aEnv(m)
	e.assistant.EstimateUSD = func(model string, usage domain.Usage) float64 {
		switch model {
		case p6aWork:
			if usage != p6aToolUsage {
				t.Fatalf("final usage=%+v", usage)
			}
			return 0.1234564
		case p6aFast:
			if usage.Input != 10 || usage.Output != 2 {
				t.Fatalf("router usage=%+v", usage)
			}
			return 0.0000004
		default:
			return 0
		}
	}
	e.say(t, "OWNER-COST-SECRET task nay sao")
	line := logs.requireTurn(t, 1, routeWork, p6aWork)
	if line["est_usd"] != 0.123457 {
		t.Fatalf("est_usd=%v", line["est_usd"])
	}
	if strings.Contains(logs.String(), "OWNER-COST-SECRET") {
		t.Fatal("cost log contains owner text")
	}

	logs2 := p6aCaptureLog(t)
	e2 := p6aEnv(&p6aModel{})
	e2.assistant.EstimateUSD = nil
	e2.say(t, "khong co gia")
	if got := logs2.requireTurn(t, 1, routeWork, p6aWork)["est_usd"]; got != float64(0) {
		t.Fatalf("nil estimator cost=%v", got)
	}
}

// TC-7/8 (REQ-5): topic and workflow context still use the router. Deep,
// reply-context, and a direct answer to the assistant's question skip it.
func TestGD2RouterRunAndSkipMatrix(t *testing.T) {
	ctx := context.Background()
	t.Run("topic and workflow", func(t *testing.T) {
		m := &p6aModel{}
		e := p6aEnv(m)
		topic := p6aJob("them test", 0, "")
		topic.topicContext = "[Context] This message is in the topic of ClickUp task 86abc."
		if res, err := e.w.converse(ctx, topic); err != nil || res.route != routeWork {
			t.Fatalf("topic result=%+v err=%v", res, err)
		}
		if res, err := e.w.converse(ctx, p6aJob("con bao lau", 42, "")); err != nil || res.route != routeWork {
			t.Fatalf("workflow result=%+v err=%v", res, err)
		}
		if len(m.jsonReqs) != 2 {
			t.Fatalf("router calls=%d", len(m.jsonReqs))
		}
	})
	t.Run("deep reply and question", func(t *testing.T) {
		m := &p6aModel{}
		e := p6aEnv(m)
		if res, _ := e.w.converse(ctx, p6aJob("phan tich", 0, assistantTierDeep)); res.route != routeDeep {
			t.Fatalf("deep route=%q", res.route)
		}
		reply := p6aJob("ok", 0, "")
		reply.replyContext = "[Context] This message replies to ClickUp task 86abc."
		if res, _ := e.w.converse(ctx, reply); res.route != routeSkip {
			t.Fatalf("reply route=%q", res.route)
		}
		p6aSeed(e, "co lam khong", "Anh muốn em làm luôn không?")
		if res, _ := e.w.converse(ctx, p6aJob("uh", 0, "")); res.route != routeWorkFollowup {
			t.Fatalf("question follow-up route=%q", res.route)
		}
		if len(m.jsonReqs) != 0 {
			t.Fatalf("router calls=%d", len(m.jsonReqs))
		}
	})
}

// TC-9/25 (REQ-3, REQ-4, REQ-5): casual Vietnamese reaches the router
// unchanged, scripted answers use the fast model, and action-like input
// escalates instead of becoming a fast answer.
func TestGD2CasualVietnameseJourneys(t *testing.T) {
	cases := []struct {
		text, raw, route, model string
	}{
		{"chao e hnay khoe ko", `{"route":"answer","reply":"Em khoe, cam on anh.","tier":"none","intent":"answer"}`, routeAnswer, p6aFast},
		{"uh lam di", `{"route":"escalate","reply":"","tier":"work","intent":"work"}`, routeWork, p6aWork},
		{"cai do sao roi", `{"route":"escalate","reply":"","tier":"work","intent":"work"}`, routeWork, p6aWork},
	}
	for _, tc := range cases {
		t.Run(tc.text, func(t *testing.T) {
			m := &p6aModel{json: []p6aJSONStep{{resp: p6aRouter(tc.raw)}}}
			e := p6aEnv(m)
			res, err := e.w.converse(context.Background(), p6aJob(tc.text, 0, ""))
			if err != nil || res.route != tc.route || res.model != tc.model {
				t.Fatalf("result=%+v err=%v", res, err)
			}
			got := m.jsonReqs[0].Messages[len(m.jsonReqs[0].Messages)-1].Text
			if got != tc.text {
				t.Fatalf("router text=%q", got)
			}
		})
	}
}

package behavior

import (
	"context"

	"github.com/LDKhangg/nexus-hub/internal/domain"
)

// RouteEvalResult is the outcome of one router call for an offline check.
// It never carries the router's reply text.
type RouteEvalResult struct {
	// Route is "answer", "work", "deep", or "work_fallback" when the router
	// failed and the turn would escalate to the work model.
	Route string
	// Tier is "none" for an answer, else "work" or "deep".
	Tier        string
	Intent      string // empty until the router returns an intent
	Size        string // none, small, medium or large
	RouterError string // fixed code, "" when the router decided
	Usage       domain.Usage
}

// EvaluateRoute runs the assistant router prompt once on text with an
// optional earlier history, on the fast model, exactly as a Telegram turn
// would. It changes no prompt and stores nothing.
func EvaluateRoute(ctx context.Context, p domain.JSONProvider, fastModel string, history []domain.Message, text string) RouteEvalResult {
	return EvaluateRouteWithCard(ctx, p, fastModel, history, "", text)
}

// EvaluateRouteWithCard runs the assistant router prompt once, adding card to
// the owner input in the same form used by a live turn. It stores nothing.
func EvaluateRouteWithCard(ctx context.Context, p domain.JSONProvider, fastModel string, history []domain.Message, card, text string) RouteEvalResult {
	a := &Assistant{FastModel: fastModel}
	if card != "" {
		text = "[Recent state] " + card + "\n" + text
	}
	d, usage, err := a.route(ctx, p, history, text, RouteEvalCardCandidates(card))
	if err != nil {
		return RouteEvalResult{Route: routeWorkFallback, Tier: "work", Intent: routeWork, Size: "none", RouterError: routerErrorCode(err), Usage: usage}
	}
	tier := "none"
	switch d.route {
	case routeWork:
		tier = "work"
	case routeDeep:
		tier = "deep"
	}
	return RouteEvalResult{Route: d.route, Tier: tier, Intent: d.intent, Size: d.size, Usage: usage}
}

// RouteEvalCardCandidates returns the number of same-kind clarification
// candidates represented by a synthetic route-eval kind or card.
func RouteEvalCardCandidates(kind string) int {
	if kind == "wf2" || kind == RouteEvalCard("wf2") {
		return 2
	}
	return 0
}

// RouteEvalCard returns the short synthetic recent-state card for kind.
func RouteEvalCard(kind string) string {
	switch kind {
	case "task":
		return "topic task: 86c1x2"
	case "wf1":
		return "open: WF-21 Fix login timeout (running); last: WF-21"
	case "offer":
		return RouteEvalCard("wf1")
	case "wf2":
		return "open: WF-21 Fix login timeout (running), WF-22 Review payment PR (running); last: WF-22"
	case "pr":
		return "last PR: nexus-hub#41 add health endpoint"
	default:
		return ""
	}
}

// RouteEvalHistory returns a small synthetic history for the route check:
// "general" is a finished greeting exchange of the General conversation;
// "task" is an exchange about one task, as a task topic would hold;
// "wf1", "wf2", "offer", and "pr" are exchanges about recent workspace items.
func RouteEvalHistory(kind string) ([]domain.Message, bool) {
	switch kind {
	case "", "none":
		return nil, true
	case "general":
		return []domain.Message{
			{Role: domain.UserRole, Text: "chào em"},
			{Role: domain.AIRole, Text: "Chào anh, em có thể giúp gì ạ."},
		}, true
	case "task":
		return []domain.Message{
			{Role: domain.UserRole, Text: "[Context] This message is in the topic of ClickUp task 86c1x2.\ntình hình task này sao rồi"},
			{Role: domain.AIRole, Text: "Task đang ở trạng thái đang làm, chưa có workflow nào đang chạy."},
		}, true
	case "wf1":
		return []domain.Message{
			{Role: domain.UserRole, Text: "WF-21 Fix login timeout đang chạy sao rồi?"},
			{Role: domain.AIRole, Text: "WF-21 Fix login timeout vẫn đang chạy."},
		}, true
	case "offer":
		return []domain.Message{
			{Role: domain.UserRole, Text: "WF-21 Fix login timeout sao rồi?"},
			{Role: domain.AIRole, Text: "WF-21 Fix login timeout bị lỗi ở bước test. Anh muốn em retry không?"},
		}, true
	case "wf2":
		return []domain.Message{
			{Role: domain.UserRole, Text: "Hai workflow đang chạy sao rồi?"},
			{Role: domain.AIRole, Text: "WF-21 Fix login timeout và WF-22 Review payment PR vẫn đang chạy."},
		}, true
	case "pr":
		return []domain.Message{
			{Role: domain.UserRole, Text: "PR nexus-hub#41 add health endpoint sao rồi?"},
			{Role: domain.AIRole, Text: "PR nexus-hub#41 add health endpoint đang chờ review."},
		}, true
	}
	return nil, false
}

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/adapters/llm"
	"github.com/LDKhangg/nexus-hub/internal/adapters/netguard"
	"github.com/LDKhangg/nexus-hub/internal/adapters/storage"
	"github.com/LDKhangg/nexus-hub/internal/behavior"
	"github.com/LDKhangg/nexus-hub/internal/domain"
	"github.com/LDKhangg/nexus-hub/internal/settings"
	"github.com/LDKhangg/nexus-hub/internal/tenant"
	"github.com/jackc/pgx/v5/pgxpool"
)

const assistantUsage = `usage: assistant route-eval --workspace-id <uuid> [--file cases.txt] [--thread-history none|general|task|wf1|wf2|pr]
  route-eval  run the assistant router prompt on a fixed set of owner messages
              (the built-in set, or --file: one "<expected>[:<size>]|<history>|<message>"
              per line; old "<expected>|<message>" lines use --thread-history;
              expected: answer, work, deep, escalate, start_work or clarify;
              size: small, medium or large;
              history: none, general, task, wf1, wf2 or pr; # starts a comment)
              and print, per case, the expected and got route, intent, tier,
              router_error and token counts. The reply text is never printed.
              Exit status is not 0 when a case does not match.`

// routeEvalCase is one owner message with the route it should get.
type routeEvalCase struct{ expected, text string }

// routeEvalInput adds the optional per-case synthetic history.
type routeEvalInput struct {
	routeEvalCase
	history string
	size    string
}

// defaultRouteEvalCases covers greetings, thanks, general questions,
// task/status questions, action requests, follow-ups and design requests.
var defaultRouteEvalCases = []routeEvalCase{
	{expected: "answer", text: "hi em"},
	{expected: "answer", text: "chào buổi sáng"},
	{expected: "answer", text: "cảm ơn nhé"},
	{expected: "answer", text: "ok, hiểu rồi"},
	{expected: "answer", text: "HTTP 429 nghĩa là gì?"},
	{expected: "answer", text: "what is the difference between a mutex and a semaphore?"},
	{expected: "work", text: "task 86c1x2 đang ở trạng thái nào?"},
	{expected: "work", text: "hôm nay có PR nào đang chờ approve không?"},
	{expected: "progress", text: "WF-12 chạy tới đâu rồi?"},
	{expected: "work", text: "tạo giúp anh một comment trên task đó nói là đã xong"},
	{expected: "work", text: "hủy workflow đang chạy đi"},
	{expected: "work", text: "nhớ giúp anh là báo cáo dạng ngắn"},
	{expected: "work", text: "ừ làm đi"},
	{expected: "deep", text: "hãy thiết kế kiến trúc tách service thanh toán khỏi monolith: các bước migrate, rủi ro, rollback và lộ trình theo tuần"},
	{expected: "deep", text: "review kỹ thiết kế này giúp anh: hàng đợi job dùng Postgres SKIP LOCKED, phân tích race condition, retry và ordering"},
}

// assistantCommand runs `assistant route-eval`.
func assistantCommand(ctx context.Context, pool *pgxpool.Pool, args []string, out io.Writer, lookup func(string) (string, bool)) error {
	if len(args) == 0 || args[0] != "route-eval" {
		return errors.New(assistantUsage)
	}
	f := commandFlags("assistant route-eval")
	ws := f.String("workspace-id", "", "workspace UUID")
	file := f.String("file", "", "cases file")
	hist := f.String("thread-history", "", "synthetic history: none, general, task, wf1, wf2 or pr")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || !tenant.ValidUUID(*ws) {
		return errors.New(assistantUsage)
	}
	history, ok := behavior.RouteEvalHistory(*hist)
	if !ok {
		return errors.New(assistantUsage)
	}
	cases := make([]routeEvalInput, len(defaultRouteEvalCases))
	for i, c := range defaultRouteEvalCases {
		cases[i] = routeEvalInput{routeEvalCase: c}
	}
	if *file != "" {
		var err error
		if cases, err = readRouteEvalInputs(*file); err != nil {
			return err
		}
	}
	if len(cases) == 0 {
		return errors.New("route-eval: no cases")
	}
	store, err := storage.NewSettingsStore(pool)
	if err != nil {
		return err
	}
	s, err := settings.Load(ctx, store)
	if err != nil {
		return err
	}
	var resolver llm.SecretResolver
	if s.LLMProvider == settings.LLMProviderAnthropic {
		r, _, err := openResolver(pool, lookup)
		if err != nil {
			return err
		}
		resolver = r
	}
	factory, err := llm.NewFactory(s, resolver, netguard.Client(0, netguard.DefaultHosts), "")
	if err != nil {
		return err
	}
	// The setup context has a short fixed deadline; each router call has its
	// own 20 s limit.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(len(cases))*30*time.Second+llmCheckSlack)
	defer cancel()
	client, err := factory.Client(rctx, *ws)
	if err != nil {
		return errors.New("route-eval: LLM provider not usable (" + llm.ErrorCode(err) + ")")
	}
	jp, ok := client.Default().(domain.JSONProvider)
	if !ok {
		return errors.New("route-eval: the provider has no structured calls (use llm_provider anthropic)")
	}
	enc := json.NewEncoder(out)
	mismatches, errorsSeen := 0, 0
	var inTok, outTok int64
	for i, c := range cases {
		caseHistoryKind := c.history
		caseHistory := history
		if caseHistoryKind == "" {
			caseHistoryKind = strings.TrimSpace(*hist)
			if caseHistoryKind == "" {
				caseHistoryKind = "none"
			}
		} else {
			caseHistory, _ = behavior.RouteEvalHistory(caseHistoryKind)
		}
		res := behavior.EvaluateRouteWithCard(rctx, jp, s.AssistantFastModel, caseHistory, behavior.RouteEvalCard(caseHistoryKind), c.text)
		match := routeMatchesSize(c.expected, c.size, res)
		if !match {
			mismatches++
		}
		if res.RouterError != "" {
			errorsSeen++
		}
		inTok += res.Usage.Input
		outTok += res.Usage.Output
		if err := enc.Encode(map[string]any{
			"case": i + 1, "expected": c.expected, "expected_size": c.size, "history": caseHistoryKind, "route": res.Route, "intent": res.Intent, "tier": res.Tier, "size": res.Size, "router_error": res.RouterError,
			"input_tokens": res.Usage.Input, "output_tokens": res.Usage.Output, "ok": match,
		}); err != nil {
			return err
		}
	}
	if err := enc.Encode(map[string]any{
		"summary": true, "cases": len(cases), "mismatches": mismatches, "router_errors": errorsSeen,
		"passed": len(cases) - mismatches, "model": s.AssistantFastModel, "history": strings.TrimSpace(*hist), "input_tokens": inTok, "output_tokens": outTok,
	}); err != nil {
		return err
	}
	if mismatches > 0 {
		return fmt.Errorf("route-eval: %d of %d cases did not match", mismatches, len(cases))
	}
	return nil
}

// routeMatches compares the expectation with the result; a router failure
// never matches, so it is visible.
func routeMatches(expected string, res behavior.RouteEvalResult) bool {
	return routeMatchesSize(expected, "", res)
}

func routeMatchesSize(expected, size string, res behavior.RouteEvalResult) bool {
	if res.RouterError != "" {
		return false
	}
	if size != "" && res.Size != size {
		return false
	}
	if expected == "escalate" {
		return res.Route == "work" || res.Route == "deep"
	}
	if expected == "start_work" || expected == "clarify" || expected == "progress" {
		if res.Intent != "" {
			return res.Intent == expected
		}
		return res.Route == "work"
	}
	return res.Route == expected
}

// readRouteEvalCases preserves the original parser result for callers that
// only need expectations and messages.
func readRouteEvalCases(path string) ([]routeEvalCase, error) {
	inputs, err := readRouteEvalInputs(path)
	if err != nil {
		return nil, err
	}
	cases := make([]routeEvalCase, len(inputs))
	for i, input := range inputs {
		cases[i] = input.routeEvalCase
	}
	return cases, nil
}

// readRouteEvalInputs reads new "<expected>|<history>|<message>" and legacy
// "<expected>|<message>" lines. A second field is history only when known.
func readRouteEvalInputs(path string) ([]routeEvalInput, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, errors.New("route-eval: cases file not readable")
	}
	defer fh.Close()
	var cases []routeEvalInput
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		exp, text, found := strings.Cut(line, "|")
		exp, text = strings.ToLower(strings.TrimSpace(exp)), strings.TrimSpace(text)
		expectedSize := ""
		if expected, size, hasSize := strings.Cut(exp, ":"); hasSize {
			exp, expectedSize = strings.TrimSpace(expected), strings.TrimSpace(size)
			switch expectedSize {
			case "small", "medium", "large":
			default:
				return nil, fmt.Errorf("route-eval: line %d: unknown expected size", n)
			}
		}
		switch exp {
		case "answer", "work", "deep", "escalate", "start_work", "clarify", "progress":
		default:
			return nil, fmt.Errorf("route-eval: line %d: unknown expected route", n)
		}
		history := ""
		if candidate, message, hasSecondSeparator := strings.Cut(text, "|"); hasSecondSeparator {
			candidate = strings.ToLower(strings.TrimSpace(candidate))
			if _, known := behavior.RouteEvalHistory(candidate); known {
				history, text = candidate, strings.TrimSpace(message)
			}
		}
		if !found || text == "" || len(text) > 2000 {
			return nil, fmt.Errorf("route-eval: line %d: needs <expected>|[<history>|]<message> (message up to 2000 bytes)", n)
		}
		cases = append(cases, routeEvalInput{routeEvalCase: routeEvalCase{expected: exp, text: text}, history: history, size: expectedSize})
		if len(cases) > 200 {
			return nil, errors.New("route-eval: at most 200 cases")
		}
	}
	if sc.Err() != nil {
		return nil, errors.New("route-eval: cases file not readable")
	}
	return cases, nil
}

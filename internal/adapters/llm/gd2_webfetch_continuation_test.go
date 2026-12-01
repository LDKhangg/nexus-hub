package llm

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/LDKhangg/nexus-hub/internal/domain"
)

const gd2PauseResp = `{"id":"m9","type":"message","role":"assistant","model":"claude-sonnet-5-5","stop_reason":"pause_turn",
 "content":[{"type":"text","text":"fetching"},
  {"type":"server_tool_use","id":"srvtoolu_1","name":"web_fetch","input":{"url":"https://example.test/a"}},
  {"type":"web_fetch_tool_result","tool_use_id":"srvtoolu_1","content":{"type":"web_fetch_tool_result_error","error_code":"url_not_accessible"}}],
 "usage":{"input_tokens":10,"output_tokens":5,"server_tool_use":{"web_fetch_requests":2}}}`

// TC-10 (REQ-4): several images keep their media types and order, all before
// the caption text.
func TestGD2AnthropicMultipleImagesKeepOrder(t *testing.T) {
	cap := &captured{}
	a := toolServer(t, 200, endTurnResp, cap)
	req := sampleRequest()
	req.Turns = []domain.Turn{{Role: domain.UserRole, Text: "so sánh", Images: []domain.ImagePart{
		{MediaType: "image/png", Data: []byte("one")}, {MediaType: "image/jpeg", Data: []byte("two")}, {MediaType: "image/webp", Data: []byte("three")},
	}}}
	if _, err := a.GenerateWithTools(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	blocks := cap.body["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if len(blocks) != 4 {
		t.Fatalf("blocks=%d", len(blocks))
	}
	for i, want := range []struct{ typ, data string }{{"image/png", "one"}, {"image/jpeg", "two"}, {"image/webp", "three"}} {
		b := blocks[i].(map[string]any)
		src := b["source"].(map[string]any)
		if b["type"] != "image" || src["media_type"] != want.typ || src["data"] != base64.StdEncoding.EncodeToString([]byte(want.data)) {
			t.Fatalf("block %d=%v", i, b)
		}
	}
	if last := blocks[3].(map[string]any); last["type"] != "text" || last["text"] != "so sánh" {
		t.Fatalf("text block=%v", last)
	}
}

// TC-18 (REQ-6): without a WebFetch config no server tool is declared, and
// the last ordinary tool keeps its cache breakpoint.
func TestGD2AnthropicNoWebFetchWhenNotRequested(t *testing.T) {
	cap := &captured{}
	a := toolServer(t, 200, endTurnResp, cap)
	req := sampleRequest()
	if _, err := a.GenerateWithTools(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(mustJSON(cap.body), "web_fetch") {
		t.Fatalf("web_fetch declared without config: %s", mustJSON(cap.body["tools"]))
	}
	tools := cap.body["tools"].([]any)
	if len(tools) != len(req.Tools) {
		t.Fatalf("tools=%d", len(tools))
	}
	if _, ok := tools[len(tools)-1].(map[string]any)["cache_control"]; !ok {
		t.Fatal("last tool lost its cache breakpoint")
	}
}

// TC-19 (REQ-6): server-tool blocks (including a fetch error) and pause_turn
// come back as an opaque continuation that is replayed unchanged.
func TestGD2AnthropicPauseTurnContinuationReplayedUnchanged(t *testing.T) {
	cap := &captured{}
	a := toolServer(t, 200, gd2PauseResp, cap)
	req := sampleRequest()
	req.Turns = req.Turns[:1]
	req.WebFetch = &domain.WebFetchConfig{MaxUses: 3, MaxContentTokens: 8000, BlockedDomains: []string{"github.com"}}
	resp, err := a.GenerateWithTools(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Stop != domain.StopPauseTurn || resp.Text != "fetching" || resp.ServerToolUses != 2 || resp.Continuation == nil || len(resp.Calls) != 0 {
		t.Fatalf("resp=%+v", resp)
	}

	cap2 := &captured{}
	a2 := toolServer(t, 200, endTurnResp, cap2)
	req.Turns = append(req.Turns, domain.Turn{Role: domain.AIRole, Text: "fetching", Raw: resp.Continuation})
	if _, err := a2.GenerateWithTools(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	msgs := cap2.body["messages"].([]any)
	if len(msgs) != 2 || msgs[1].(map[string]any)["role"] != "assistant" {
		t.Fatalf("messages=%v", msgs)
	}
	content := msgs[1].(map[string]any)["content"].([]any)
	var types []string
	for _, c := range content {
		types = append(types, c.(map[string]any)["type"].(string))
	}
	if strings.Join(types, ",") != "text,server_tool_use,web_fetch_tool_result" {
		t.Fatalf("replayed types=%v", types)
	}
	raw := mustJSON(content)
	for _, want := range []string{"srvtoolu_1", "https://example.test/a", "url_not_accessible"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("replay lost %q: %s", want, raw)
		}
	}

	t.Run("raw content on a user turn is refused", func(t *testing.T) {
		bad := sampleRequest()
		bad.Turns = []domain.Turn{{Role: domain.UserRole, Text: "x", Raw: resp.Continuation}}
		if _, err := a2.GenerateWithTools(context.Background(), bad); err == nil {
			t.Fatal("user turn with raw assistant content accepted")
		}
	})
}

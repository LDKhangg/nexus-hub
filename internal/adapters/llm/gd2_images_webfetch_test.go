package llm

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/LDKhangg/nexus-hub/internal/domain"
)

// TC-10/TC-11 (REQ-4): Anthropic sends image blocks before text. CLI
// providers reject image turns with the shared sentinel.
func TestGD2ImageTransport(t *testing.T) {
	cap := &captured{}
	a := toolServer(t, 200, endTurnResp, cap)
	req := sampleRequest()
	req.Turns = []domain.Turn{{Role: domain.UserRole, Text: "describe", Images: []domain.ImagePart{{MediaType: "image/png", Data: []byte("pixels")}}}}
	if _, err := a.GenerateWithTools(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	blocks := cap.body["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if len(blocks) != 2 || blocks[0].(map[string]any)["type"] != "image" || blocks[1].(map[string]any)["type"] != "text" {
		t.Fatalf("blocks=%v", blocks)
	}
	source := blocks[0].(map[string]any)["source"].(map[string]any)
	if source["media_type"] != "image/png" || source["data"] != base64.StdEncoding.EncodeToString([]byte("pixels")) {
		t.Fatalf("source=%v", source)
	}
	if _, _, err := ToolPrompt(req); !errors.Is(err, domain.ErrImagesUnsupported) {
		t.Fatalf("CLI error=%v", err)
	}
	req.Turns[0].Role = domain.AIRole
	if _, err := a.GenerateWithTools(context.Background(), req); !errors.Is(err, domain.ErrImagesUnsupported) {
		t.Fatalf("assistant image error=%v", err)
	}
}

// TC-18/TC-19 (REQ-6): web_fetch receives fixed bounds and blocked domains,
// and disappears when omitted while the last ordinary tool gets cache control.
func TestGD2AnthropicWebFetchShape(t *testing.T) {
	cap := &captured{}
	a := toolServer(t, 200, endTurnResp, cap)
	req := sampleRequest()
	req.WebFetch = &domain.WebFetchConfig{MaxUses: 3, MaxContentTokens: 8000, BlockedDomains: []string{"github.com", "app.clickup.com"}}
	if _, err := a.GenerateWithTools(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	raw := mustJSON(cap.body)
	for _, want := range []string{"web_fetch_20260209", `"max_uses":3`, `"max_content_tokens":8000`, "github.com", "app.clickup.com"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("missing %q in %s", want, raw)
		}
	}
	tools := cap.body["tools"].([]any)
	if len(tools) != len(req.Tools)+1 {
		t.Fatalf("tools=%v", tools)
	}
	if _, ok := tools[len(req.Tools)-1].(map[string]any)["cache_control"]; ok {
		t.Fatal("ordinary tool retained cache breakpoint before web_fetch")
	}
}

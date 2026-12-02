package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/LDKhangg/nexus-hub/internal/domain"
	"github.com/anthropics/anthropic-sdk-go/v2"
)

// APIError is an Anthropic HTTP failure with the response body withheld:
// bodies may echo prompt content.
type APIError struct {
	StatusCode int
	Retryable  bool
}

func (e *APIError) Error() string { return fmt.Sprintf("anthropic: http %d", e.StatusCode) }

// HTTPStatusCode and IsRetryable expose only safe failure metadata to callers.
func (e *APIError) HTTPStatusCode() int { return e.StatusCode }
func (e *APIError) IsRetryable() bool   { return e.Retryable }

// safeErr strips upstream bodies from SDK errors.
func safeErr(err error) error {
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		code := apiErr.StatusCode
		return &APIError{StatusCode: code, Retryable: code == 408 || code == 409 || code == 429 || code >= 500}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &APIError{Retryable: true}
}

func toolParam(d domain.ToolDef) (anthropic.ToolParam, error) {
	var schema map[string]any
	if err := json.Unmarshal(d.InputSchema, &schema); err != nil {
		return anthropic.ToolParam{}, fmt.Errorf("tool %s: invalid input schema", d.Name)
	}
	in := anthropic.ToolInputSchemaParam{Properties: schema["properties"], ExtraFields: map[string]any{}}
	if req, ok := schema["required"].([]any); ok {
		for _, r := range req {
			if s, ok := r.(string); ok {
				in.Required = append(in.Required, s)
			}
		}
	}
	for k, v := range schema {
		if k != "properties" && k != "required" && k != "type" {
			in.ExtraFields[k] = v
		}
	}
	p := anthropic.ToolParam{Name: d.Name, InputSchema: in}
	if d.Description != "" {
		p.Description = anthropic.String(d.Description)
	}
	return p, nil
}

// GenerateWithTools runs one tool-calling step. With CacheStatic, the system
// block and the last tool carry ephemeral cache breakpoints. CacheHistory adds
// one on the newest turn.
func (a *Anthropic) GenerateWithTools(ctx context.Context, req *domain.ToolRequest) (*domain.ToolResponse, error) {
	if req == nil || len(req.Turns) == 0 {
		return nil, errors.New("anthropic tools: empty request")
	}
	model := req.Model
	if model == "" {
		model = a.defaultModel
	}
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = a.defaultMaxTokens
	}
	params := anthropic.MessageNewParams{Model: model, MaxTokens: maxTokens}
	if req.System != "" {
		sys := anthropic.TextBlockParam{Text: req.System}
		if req.CacheStatic {
			sys.CacheControl = anthropic.NewCacheControlEphemeralParam()
		}
		params.System = []anthropic.TextBlockParam{sys}
	}
	for i, d := range req.Tools {
		p, err := toolParam(d)
		if err != nil {
			return nil, err
		}
		if req.CacheStatic && req.WebFetch == nil && i == len(req.Tools)-1 {
			p.CacheControl = anthropic.NewCacheControlEphemeralParam()
		}
		params.Tools = append(params.Tools, anthropic.ToolUnionParam{OfTool: &p})
	}
	if req.WebFetch != nil {
		webFetch := anthropic.WebFetchTool20260209Param{}
		webFetch.MaxUses = anthropic.Int(req.WebFetch.MaxUses)
		webFetch.MaxContentTokens = anthropic.Int(req.WebFetch.MaxContentTokens)
		webFetch.BlockedDomains = append([]string(nil), req.WebFetch.BlockedDomains...)
		if req.CacheStatic {
			webFetch.CacheControl = anthropic.NewCacheControlEphemeralParam()
		}
		params.Tools = append(params.Tools, anthropic.ToolUnionParam{OfWebFetchTool20260209: &webFetch})
	}
	for i, t := range req.Turns {
		var blocks []anthropic.ContentBlockParamUnion
		if len(t.Images) > 0 && t.Role != domain.UserRole {
			return nil, domain.ErrImagesUnsupported
		}
		if t.Raw != nil {
			if t.Role != domain.AIRole {
				return nil, fmt.Errorf("anthropic tools: turn %d raw content has non-assistant role", i)
			}
			var ok bool
			blocks, ok = t.Raw.([]anthropic.ContentBlockParamUnion)
			if !ok {
				return nil, fmt.Errorf("anthropic tools: turn %d raw content has wrong type", i)
			}
		} else {
			for j, r := range t.Results {
				block := anthropic.NewToolResultBlock(r.CallID, r.Content, r.IsError)
				if req.CacheHistory && i == len(req.Turns)-1 && t.Text == "" && j == len(t.Results)-1 {
					block.OfToolResult.CacheControl = anthropic.NewCacheControlEphemeralParam()
				}
				blocks = append(blocks, block)
			}
			for _, image := range t.Images {
				blocks = append(blocks, anthropic.NewImageBlockBase64(image.MediaType, base64.StdEncoding.EncodeToString(image.Data)))
			}
			if t.Text != "" {
				block := anthropic.NewTextBlock(t.Text)
				if req.CacheHistory && i == len(req.Turns)-1 {
					block.OfText.CacheControl = anthropic.NewCacheControlEphemeralParam()
				}
				blocks = append(blocks, block)
			}
			for _, c := range t.Calls {
				var input any = json.RawMessage(c.Input)
				if len(c.Input) == 0 {
					input = map[string]any{}
				}
				blocks = append(blocks, anthropic.NewToolUseBlock(c.ID, input, c.Name))
			}
		}
		if len(blocks) == 0 {
			return nil, fmt.Errorf("anthropic tools: turn %d is empty", i)
		}
		switch t.Role {
		case domain.UserRole:
			params.Messages = append(params.Messages, anthropic.NewUserMessage(blocks...))
		case domain.AIRole:
			params.Messages = append(params.Messages, anthropic.NewAssistantMessage(blocks...))
		default:
			return nil, fmt.Errorf("anthropic tools: turn %d has unknown role", i)
		}
	}

	resp, err := a.client.Messages.New(ctx, params)
	if err != nil {
		return nil, safeErr(err)
	}
	out := &domain.ToolResponse{
		Usage:          usageOf(resp.Usage),
		ServerToolUses: int(resp.Usage.ServerToolUse.WebFetchRequests),
	}
	var text strings.Builder
	needsContinuation := resp.StopReason == anthropic.StopReasonPauseTurn
	for _, block := range resp.Content {
		switch b := block.AsAny().(type) {
		case anthropic.TextBlock:
			text.WriteString(b.Text)
		case anthropic.ToolUseBlock:
			out.Calls = append(out.Calls, domain.ToolCall{ID: b.ID, Name: b.Name, Input: b.Input})
		default:
			needsContinuation = true
		}
	}
	if needsContinuation {
		continuation := make([]anthropic.ContentBlockParamUnion, 0, len(resp.Content))
		for _, block := range resp.Content {
			continuation = append(continuation, block.ToParam())
		}
		out.Continuation = continuation
	}
	out.Text = text.String()
	switch resp.StopReason {
	case anthropic.StopReasonToolUse:
		out.Stop = domain.StopToolUse
	case anthropic.StopReasonMaxTokens:
		out.Stop = domain.StopMaxTokens
	case anthropic.StopReasonRefusal:
		out.Stop = domain.StopRefusal
	case anthropic.StopReasonPauseTurn:
		out.Stop = domain.StopPauseTurn
	default:
		out.Stop = domain.StopEndTurn
	}
	return out, nil
}

var _ domain.ToolCallingProvider = (*Anthropic)(nil)

package githubtools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strings"

	"github.com/LDKhangg/nexus-hub/internal/agent/tools"
	"github.com/LDKhangg/nexus-hub/internal/tenant"
)

// ToolPRDiff is the name of the pull request diff tool.
const ToolPRDiff = "github_pr_diff"

const (
	diffFilesPerPage = 100
	diffMaxPages     = 3
	// DiffMinBytes and DiffMaxBytes bound the max_bytes input.
	DiffMinBytes = 1000
	DiffMaxBytes = 200000
	diffTruncMsg = "\n[diff truncated]"
)

// diffTool is github_pr_diff: it reads the title and the changed files of
// one pull request as a hub GitHub account of type pat. Like the approval
// it is AccountScoped and ActionOnly; only the behavior engine's run-level
// executor runs it, to give the model the change it comments on.
type diffTool struct {
	api  API
	spec tools.ToolSpec
	ap   *approveTool // shares the account-scoped request helper
}

var (
	_ tools.AccountScoped = (*diffTool)(nil)
	_ tools.ActionOnly    = (*diffTool)(nil)
)

// NewDiffTool returns github_pr_diff. Input:
// {"account":"<hub account name>","repo":"owner/name","number":<n>,"max_bytes":<n>}.
// Its output is the title line, then each changed file as
// "name (status +a -d)" followed by its patch. Binary files and files
// without a patch are listed by name; secret paths get "[patch withheld]".
// The output holds at most max_bytes bytes and ends with "[diff truncated]"
// when more was left out.
func NewDiffTool(api API) tools.Tool {
	return &diffTool{api: api, ap: &approveTool{api: api}, spec: tools.ToolSpec{
		Name: ToolPRDiff,
		Description: "Read the title and the changed files (with patches, up to max_bytes) of a pull request as the named hub GitHub account (type pat). " +
			"Used by the behavior engine to write a review comment.",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` +
			`"account":{"type":"string","minLength":1,"maxLength":63},` +
			`"repo":{"type":"string","description":"owner/name"},"number":{"type":"integer","minimum":1},` +
			`"max_bytes":{"type":"integer","minimum":1000,"maximum":200000}},` +
			`"required":["account","repo","number","max_bytes"]}`),
		Tier: tenant.TierRead,
	}}
}

func (t *diffTool) Spec() tools.ToolSpec { return t.spec }
func (t *diffTool) UsesNetwork() bool    { return true }
func (t *diffTool) ActionOnly()          {}

type diffInput struct {
	Account  string  `json:"account"`
	Repo     string  `json:"repo"`
	Number   float64 `json:"number"`
	MaxBytes float64 `json:"max_bytes"`
}

func decodeDiff(raw json.RawMessage) (diffInput, error) {
	var in diffInput
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return in, toolErr("invalid_input")
	}
	if !tenant.ValidCredentialRef(in.Account) || !tenant.ValidRepo(in.Repo) ||
		in.Number < 1 || in.Number > 1e9 || in.Number != math.Trunc(in.Number) ||
		in.MaxBytes < DiffMinBytes || in.MaxBytes > DiffMaxBytes || in.MaxBytes != math.Trunc(in.MaxBytes) {
		return in, toolErr("invalid_input")
	}
	return in, nil
}

// Target implements tools.AccountScoped.
func (t *diffTool) Target(raw json.RawMessage) (string, string, error) {
	in, err := decodeDiff(raw)
	if err != nil {
		return "", "", err
	}
	return in.Account, in.Repo, nil
}

func (t *diffTool) Run(ctx context.Context, c tools.Call) (tools.ToolOutput, error) {
	in, err := decodeDiff(c.Input)
	if err != nil {
		return tools.ToolOutput{}, err
	}
	switch {
	case c.Account == nil || c.Account.Name != in.Account:
		return tools.ToolOutput{}, deniedErr(CodeAccountNotFound)
	case c.Account.Type != "pat":
		return tools.ToolOutput{}, deniedErr(CodeAccountNotPAT)
	case strings.TrimSpace(c.Account.Login) == "":
		return tools.ToolOutput{}, deniedErr(CodeAccountNotFound)
	}
	n := int64(in.Number)
	var p pull
	if err := t.ap.do(ctx, c, in.Repo, "GET", fmt.Sprintf("/repos/%s/pulls/%d", in.Repo, n), nil, &p, false); err != nil {
		return tools.ToolOutput{}, err
	}
	limit := int(in.MaxBytes)
	var sb strings.Builder
	sb.WriteString("title: " + strings.Join(strings.Fields(p.Title), " ") + "\n")
	truncated := false
	patched := false
	files := 0
pages:
	for page := 1; page <= diffMaxPages; page++ {
		q := url.Values{}
		q.Set("per_page", fmt.Sprint(diffFilesPerPage))
		q.Set("page", fmt.Sprint(page))
		var fs []struct {
			Filename         string `json:"filename"`
			Status           string `json:"status"`
			Patch            string `json:"patch"`
			PreviousFilename string `json:"previous_filename"`
			Additions        int    `json:"additions"`
			Deletions        int    `json:"deletions"`
		}
		if err := t.ap.do(ctx, c, in.Repo, "GET", fmt.Sprintf("/repos/%s/pulls/%d/files?%s", in.Repo, n, q.Encode()), nil, &fs, false); err != nil {
			return tools.ToolOutput{}, err
		}
		for _, f := range fs {
			head := fmt.Sprintf("%s (%s +%d -%d)\n", f.Filename, f.Status, f.Additions, f.Deletions)
			body := ""
			switch {
			case f.Patch == "":
			case tools.DeniedPath(f.Filename) || (f.PreviousFilename != "" && tools.DeniedPath(f.PreviousFilename)):
				body = "[patch withheld]\n"
			default:
				body = f.Patch + "\n"
			}
			room := limit - len(diffTruncMsg) - sb.Len()
			if len(head)+len(body) <= room {
				sb.WriteString(head + body)
				files++
				patched = patched || body != ""
				continue
			}
			// Whole-file cut: this file and the rest are left out. Only
			// when no patch fit at all, a leading part of this one is kept.
			if !patched && body != "" && room > len(head) {
				part := strings.ToValidUTF8(body[:room-len(head)], "")
				sb.WriteString(head + part)
				files++
			}
			truncated = true
			break pages
		}
		if len(fs) < diffFilesPerPage {
			break
		}
		if page == diffMaxPages {
			truncated = true
		}
	}
	if truncated {
		sb.WriteString(diffTruncMsg)
	}
	return tools.ToolOutput{Text: sb.String(), Summary: fmt.Sprintf("%d files", files)}, nil
}

// Package github is a small stdlib GitHub REST client. Tokens never appear
// in errors or logs; error text carries only a safe code.
package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/adapters/netguard"
	"github.com/LDKhangg/nexus-hub/internal/tenant"
)

const (
	apiBase          = "https://api.github.com"
	maxResponseBytes = 2 << 20
)

// GitHubError is a safe, classified API failure.
type GitHubError struct {
	Code       string
	Retryable  bool
	RetryAfter time.Duration
}

func (e *GitHubError) Error() string { return "github: " + e.Code }

// Client calls the REST API with per-call credentials.
type Client struct {
	http     *http.Client
	creds    Credentials
	baseURL  string
	download *http.Client // redirect targets of DoRaw; nil: DoRaw refuses redirects
}

func NewClient(httpc *http.Client, creds Credentials) *Client {
	return &Client{http: noRedirect(httpc), creds: creds, baseURL: apiBase}
}

// noRedirect copies the client and refuses to follow redirects, so a 301
// for a renamed repository surfaces as repo_moved.
func noRedirect(httpc *http.Client) *http.Client {
	if httpc == nil {
		httpc = &http.Client{Timeout: 30 * time.Second}
	}
	cp := *httpc
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &cp
}

// Do performs one API request as account, scoped to repo with perms.
func (c *Client) Do(ctx context.Context, workspaceID string, account tenant.GitHubAccount, repo string, perms map[string]string, method, path string, body, out any) error {
	if c.creds == nil {
		return &GitHubError{Code: "missing_credentials"}
	}
	tok, err := c.creds.Token(ctx, workspaceID, account, repo, perms)
	if err != nil {
		return err
	}
	return doJSON(ctx, c.http, c.baseURL, method, path, "Bearer "+tok, body, out)
}

func transportErr(err error) error {
	var de *netguard.DeniedError
	if errors.As(err, &de) {
		return &GitHubError{Code: de.Code}
	}
	return &GitHubError{Code: "network_error", Retryable: true}
}

// statusErr classifies a non-2xx response; nil for success.
func statusErr(resp *http.Response) error {
	s := resp.StatusCode
	if s >= 200 && s < 300 {
		return nil
	}
	switch {
	case s == http.StatusTooManyRequests || (s == http.StatusForbidden && (resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "")):
		return &GitHubError{Code: "rate_limited", Retryable: true, RetryAfter: retryAfter(resp)}
	case s >= 300 && s < 400:
		return &GitHubError{Code: "repo_moved"}
	case s == http.StatusUnauthorized:
		return &GitHubError{Code: "unauthorized"}
	case s == http.StatusForbidden:
		return &GitHubError{Code: "forbidden"}
	case s == http.StatusNotFound:
		return &GitHubError{Code: "not_found"}
	case s == http.StatusConflict || s == http.StatusUnprocessableEntity || s == http.StatusMethodNotAllowed:
		return &GitHubError{Code: "conflict"}
	case s >= 500:
		return &GitHubError{Code: "server_error", Retryable: true}
	}
	return &GitHubError{Code: "http_" + strconv.Itoa(s)}
}

func retryAfter(resp *http.Response) time.Duration {
	if v, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && v >= 0 {
		return time.Duration(v) * time.Second
	}
	if v, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		if d := time.Until(time.Unix(v, 0)); d > 0 {
			return d
		}
	}
	return 0
}

// NewClientAt is NewClient against another API base (GitHub Enterprise or
// a local test server).
func NewClientAt(baseURL string, httpc *http.Client, creds Credentials) *Client {
	c := NewClient(httpc, creds)
	c.baseURL = baseURL
	return c
}

// ArtifactDownloadHosts are the hosts a workflow artifact download is
// redirected to. A download client built for DoRaw allows only these.
func ArtifactDownloadHosts() []string {
	hosts := []string{"pipelines.actions.githubusercontent.com"}
	for i := 0; i < 20; i++ {
		hosts = append(hosts, "productionresultssa"+strconv.Itoa(i)+".blob.core.windows.net")
	}
	return hosts
}

// WithDownloadClient sets the client DoRaw uses for the redirect target of
// an artifact download. It must restrict hosts (netguard) and never follow
// redirects.
func (c *Client) WithDownloadClient(hc *http.Client) *Client {
	c.download = hc
	return c
}

// DoRaw performs one GET as account and returns the body, at most limit
// bytes (more is code "too_large"). A redirect (an artifact zip) is followed
// once, over https, without credentials, with the download client.
func (c *Client) DoRaw(ctx context.Context, workspaceID string, account tenant.GitHubAccount, repo string, perms map[string]string, path string, limit int64) ([]byte, error) {
	if c.creds == nil {
		return nil, &GitHubError{Code: "missing_credentials"}
	}
	tok, err := c.creds.Token(ctx, workspaceID, account, repo, perms)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, &GitHubError{Code: "invalid_request"}
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "nexus-hub")
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, transportErr(err)
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc := resp.Header.Get("Location")
		resp.Body.Close()
		u, perr := url.Parse(loc)
		if c.download == nil || perr != nil || u.Scheme != "https" || u.User != nil || u.Host == "" {
			return nil, &GitHubError{Code: "download_unavailable"}
		}
		dreq, derr := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if derr != nil {
			return nil, &GitHubError{Code: "invalid_request"}
		}
		dreq.Header.Set("User-Agent", "nexus-hub")
		if resp, err = c.download.Do(dreq); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, transportErr(err)
		}
	}
	defer resp.Body.Close()
	if gerr := statusErr(resp); gerr != nil {
		return nil, gerr
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, &GitHubError{Code: "network_error", Retryable: true}
	}
	if int64(len(data)) > limit {
		return nil, &GitHubError{Code: "too_large"}
	}
	return data, nil
}

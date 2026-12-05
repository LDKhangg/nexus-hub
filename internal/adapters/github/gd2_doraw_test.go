package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/LDKhangg/nexus-hub/internal/tenant"
)

type hbCreds struct{ token string }

func (c hbCreds) Token(context.Context, string, tenant.GitHubAccount, string, map[string]string) (string, error) {
	return c.token, nil
}

type hbRec struct {
	mu    sync.Mutex
	auths []string
	paths []string
}

func (r *hbRec) note(req *http.Request) {
	r.mu.Lock()
	r.auths = append(r.auths, req.Header.Get("Authorization"))
	r.paths = append(r.paths, req.URL.Path)
	r.mu.Unlock()
}

func (r *hbRec) n() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.paths) }

const hbToken = "ghs_secret_installation_token"

var hbAccount = tenant.GitHubAccount{Name: "personal", Type: "pat"}

func hbDoRaw(c *Client, limit int64) ([]byte, error) {
	return c.DoRaw(context.Background(), "ws", hbAccount, "o/r", map[string]string{"actions": "read"}, "/repos/o/r/actions/artifacts/9/zip", limit)
}

// HB19, HB20: redirect target gets the body request without credentials.
func TestHBDoRawRedirectDropsCredentials(t *testing.T) {
	var dl hbRec
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dl.note(r)
		_, _ = w.Write([]byte("ZIPDATA"))
	}))
	defer target.Close()
	var api hbRec
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.note(r)
		http.Redirect(w, r, target.URL+"/blob?sig=abc", http.StatusFound)
	}))
	defer apiSrv.Close()
	c := NewClientAt(apiSrv.URL, apiSrv.Client(), hbCreds{hbToken}).WithDownloadClient(target.Client())
	data, err := hbDoRaw(c, 1<<20)
	if err != nil || string(data) != "ZIPDATA" {
		t.Fatalf("data=%q err=%v", data, err)
	}
	if len(api.auths) != 1 || api.auths[0] != "Bearer "+hbToken || api.paths[0] != "/repos/o/r/actions/artifacts/9/zip" {
		t.Fatalf("api request: auths=%v paths=%v", api.auths, api.paths)
	}
	if dl.n() != 1 || dl.auths[0] != "" {
		t.Fatalf("download request leaked credentials: %v", dl.auths)
	}
}

// HB21: a redirect that is not plain https to a named host is refused.
func TestHBDoRawRefusesUnsafeRedirects(t *testing.T) {
	var dl hbRec
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dl.note(r)
		_, _ = w.Write([]byte("X"))
	}))
	defer target.Close()
	httpURL := "http://" + strings.TrimPrefix(target.URL, "https://")
	userinfo := "https://user:pw@" + strings.TrimPrefix(target.URL, "https://")
	for name, loc := range map[string]string{
		"http scheme": httpURL + "/blob",
		"userinfo":    userinfo + "/blob",
		"empty host":  "https:///blob",
		"no location": "",
		"bad url":     "https://%zz/blob",
		"relative":    "/blob",
	} {
		t.Run(name, func(t *testing.T) {
			apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if loc != "" {
					w.Header().Set("Location", loc)
				}
				w.WriteHeader(http.StatusFound)
			}))
			defer apiSrv.Close()
			c := NewClientAt(apiSrv.URL, apiSrv.Client(), hbCreds{hbToken}).WithDownloadClient(target.Client())
			_, err := hbDoRaw(c, 1<<20)
			var ge *GitHubError
			// Go's own client rejects an unparsable Location itself, before
			// DoRaw sees it (network_error); every other case is refused by
			// DoRaw. Either way it fails closed without contacting the host.
			want := "download_unavailable"
			if name == "bad url" {
				want = "network_error"
			}
			if err == nil || !asGH(err, &ge) || ge.Code != want {
				t.Fatalf("err=%v want %s", err, want)
			}
			if dl.n() != 0 {
				t.Fatalf("download host was contacted")
			}
		})
	}
}

func asGH(err error, out **GitHubError) bool {
	ge, ok := err.(*GitHubError)
	if ok {
		*out = ge
	}
	return ok
}

// HB22: without a download client a redirect is refused.
func TestHBDoRawNoDownloadClientRefusesRedirect(t *testing.T) {
	var dl hbRec
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { dl.note(r) }))
	defer target.Close()
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/blob", http.StatusFound)
	}))
	defer apiSrv.Close()
	c := NewClientAt(apiSrv.URL, apiSrv.Client(), hbCreds{hbToken})
	_, err := hbDoRaw(c, 1<<20)
	var ge *GitHubError
	if err == nil || !asGH(err, &ge) || ge.Code != "download_unavailable" || dl.n() != 0 {
		t.Fatalf("err=%v dl=%d", err, dl.n())
	}
}

// HB23: the download client decides which hosts are reachable; the allow
// list holds only GitHub's artifact hosts.
func TestHBDoRawDownloadClientHostRestriction(t *testing.T) {
	var dl hbRec
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { dl.note(r) }))
	defer target.Close()
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/blob", http.StatusFound)
	}))
	defer apiSrv.Close()
	deny := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, http.ErrHandlerTimeout
	})}
	c := NewClientAt(apiSrv.URL, apiSrv.Client(), hbCreds{hbToken}).WithDownloadClient(deny)
	if _, err := hbDoRaw(c, 1<<20); err == nil || dl.n() != 0 {
		t.Fatalf("err=%v dl=%d", err, dl.n())
	}
	for _, h := range ArtifactDownloadHosts() {
		if h != "pipelines.actions.githubusercontent.com" && !(strings.HasPrefix(h, "productionresultssa") && strings.HasSuffix(h, ".blob.core.windows.net")) {
			t.Fatalf("unexpected download host %q", h)
		}
		if strings.Contains(h, "*") || strings.HasPrefix(h, ".") {
			t.Fatalf("wildcard host %q", h)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// HB24: body over the limit is too_large; exactly the limit is fine.
func TestHBDoRawLimit(t *testing.T) {
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("a", 100)))
	}))
	defer apiSrv.Close()
	c := NewClientAt(apiSrv.URL, apiSrv.Client(), hbCreds{hbToken})
	if data, err := hbDoRaw(c, 100); err != nil || len(data) != 100 {
		t.Fatalf("at limit: len=%d err=%v", len(data), err)
	}
	_, err := hbDoRaw(c, 99)
	var ge *GitHubError
	if err == nil || !asGH(err, &ge) || ge.Code != "too_large" {
		t.Fatalf("over limit err=%v", err)
	}
}

// HB25: the second hop is never followed.
func TestHBDoRawSecondRedirectNotFollowed(t *testing.T) {
	var third hbRec
	last := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { third.note(r) }))
	defer last.Close()
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, last.URL+"/more", http.StatusFound)
	}))
	defer target.Close()
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/blob", http.StatusFound)
	}))
	defer apiSrv.Close()
	// The download client trusts both TLS servers' certificates but, like
	// netguard.Client, must never follow redirects: use a copy that refuses.
	dc := *target.Client()
	dc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c := NewClientAt(apiSrv.URL, apiSrv.Client(), hbCreds{hbToken}).WithDownloadClient(&dc)
	data, err := hbDoRaw(c, 1<<20)
	if third.n() != 0 {
		t.Fatalf("second redirect was followed")
	}
	if err == nil {
		t.Fatalf("a 302 body was returned as data: %q", data)
	}
}

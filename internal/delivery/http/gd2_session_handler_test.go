package http

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/LDKhangg/nexus-hub/internal/behavior"
	"github.com/labstack/echo/v4"
)

var hbDeviceToken = "nhw_" + strings.Repeat("a", 43)

const hbLease = "lease-secret-ok"

type hbAuth struct{}

func (hbAuth) Enroll(context.Context, string, string, []string) (behavior.WorkerDevice, string, error) {
	return behavior.WorkerDevice{}, "", behavior.ErrNotFound
}
func (hbAuth) Authenticate(context.Context, string) (behavior.WorkerDevice, error) {
	return behavior.WorkerDevice{ID: "dev-1", WorkspaceID: "ws"}, nil
}

// hbLeases accepts only job "job-1" with the right lease token; other jobs
// behave per the table (finished, expired, missing).
type hbLeases struct {
	behavior.WorkerLeases
	mu    sync.Mutex
	calls int
}

func (l *hbLeases) Heartbeat(_ context.Context, device behavior.WorkerDevice, jobID, token string) (behavior.WorkerJob, error) {
	l.mu.Lock()
	l.calls++
	l.mu.Unlock()
	switch {
	case jobID == "job-finished":
		return behavior.WorkerJob{}, behavior.ErrConflict
	case jobID == "job-missing":
		return behavior.WorkerJob{}, behavior.ErrNotFound
	case jobID != "job-1" || token != hbLease || device.ID != "dev-1":
		return behavior.WorkerJob{}, behavior.ErrConflict
	}
	return behavior.WorkerJob{ID: jobID, WorkspaceID: "ws", ExecutionID: 41}, nil
}

type hbHelper struct {
	mu       sync.Mutex
	ciErr    error
	sayErr   error
	ciText   string
	ciCalls  int
	says     []string
	sayCalls int
}

func (h *hbHelper) SessionCI(context.Context, behavior.WorkerJob) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ciCalls++
	return h.ciText, h.ciErr
}

func (h *hbHelper) SessionSay(_ context.Context, _ behavior.WorkerJob, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sayCalls++
	if h.sayErr == nil {
		h.says = append(h.says, text)
	}
	return h.sayErr
}

func hbServer(helper behavior.WorkerSessionHelper) (*echo.Echo, *hbLeases) {
	e := echo.New()
	leases := &hbLeases{}
	h := NewWorkerHandler(hbAuth{}, hbAuth{}).WithLeases(leases, nil)
	if helper != nil {
		h.WithSessionHelper(helper)
	}
	h.Register(e)
	return e, leases
}

func hbPost(e *echo.Echo, path string, body any) *httptest.ResponseRecorder {
	var raw []byte
	switch b := body.(type) {
	case string:
		raw = []byte(b)
	case []byte:
		raw = b
	default:
		raw, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(stdhttp.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+hbDeviceToken)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func hbCIPath(job string) string  { return "/worker/v1/jobs/" + job + "/ci" }
func hbSayPath(job string) string { return "/worker/v1/jobs/" + job + "/say" }

// HB30
func TestHBSessionCIValidLease(t *testing.T) {
	helper := &hbHelper{ciText: "CI abc1234: success"}
	e, _ := hbServer(helper)
	rec := hbPost(e, hbCIPath("job-1"), map[string]string{"lease_token": hbLease})
	var got map[string]string
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got["text"] != "CI abc1234: success" {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

// HB31: wrong, expired, foreign or finished lease: 409 and nothing runs.
func TestHBSessionHelperStaleLeaseIs409(t *testing.T) {
	cases := map[string]struct{ job, token string }{
		"wrong token":  {"job-1", "not-the-lease"},
		"foreign job":  {"job-other", hbLease},
		"finished job": {"job-finished", hbLease},
		"unknown job":  {"job-missing", hbLease},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			helper := &hbHelper{ciText: "x"}
			e, _ := hbServer(helper)
			for _, rec := range []*httptest.ResponseRecorder{
				hbPost(e, hbCIPath(tc.job), map[string]string{"lease_token": tc.token}),
				hbPost(e, hbSayPath(tc.job), map[string]string{"lease_token": tc.token, "text": "hi"}),
			} {
				if rec.Code != 409 || !strings.Contains(rec.Body.String(), "conflict") {
					t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
				}
			}
			if helper.ciCalls != 0 || helper.sayCalls != 0 {
				t.Fatalf("helper ran: ci=%d say=%d", helper.ciCalls, helper.sayCalls)
			}
		})
	}
}

// HB32
func TestHBSessionHelperNotSessionAndMissingPieces(t *testing.T) {
	helper := &hbHelper{ciErr: behavior.ErrNotSessionJob, sayErr: behavior.ErrNotSessionJob}
	e, _ := hbServer(helper)
	if rec := hbPost(e, hbCIPath("job-1"), map[string]string{"lease_token": hbLease}); rec.Code != 409 {
		t.Fatalf("ci non-session status=%d", rec.Code)
	}
	if rec := hbPost(e, hbSayPath("job-1"), map[string]string{"lease_token": hbLease, "text": "hi"}); rec.Code != 409 {
		t.Fatalf("say non-session status=%d", rec.Code)
	}
	if rec := hbPost(e, hbCIPath("job-1"), map[string]string{}); rec.Code != 400 {
		t.Fatalf("ci without lease_token status=%d", rec.Code)
	}
	if rec := hbPost(e, hbSayPath("job-1"), map[string]string{"text": "hi"}); rec.Code != 400 {
		t.Fatalf("say without lease_token status=%d", rec.Code)
	}
	if rec := hbPost(e, hbCIPath("job-1"), "{not json"); rec.Code != 400 {
		t.Fatalf("ci bad json status=%d", rec.Code)
	}
	noHelper, _ := hbServer(nil)
	for _, rec := range []*httptest.ResponseRecorder{
		hbPost(noHelper, hbCIPath("job-1"), map[string]string{"lease_token": hbLease}),
		hbPost(noHelper, hbSayPath("job-1"), map[string]string{"lease_token": hbLease, "text": "hi"}),
	} {
		if rec.Code != 404 {
			t.Fatalf("no helper wired status=%d", rec.Code)
		}
	}
}

// HB33
func TestHBSayValidTrimsText(t *testing.T) {
	helper := &hbHelper{}
	e, _ := hbServer(helper)
	rec := hbPost(e, hbSayPath("job-1"), map[string]string{"lease_token": hbLease, "text": "  đang chờ CI \n"})
	if rec.Code != 200 || len(helper.says) != 1 || helper.says[0] != "đang chờ CI" {
		t.Fatalf("status=%d says=%q body=%s", rec.Code, helper.says, rec.Body.String())
	}
}

// HB34: bad text is 400 before the lease is touched; 500 runes is the cap.
func TestHBSayTextValidation(t *testing.T) {
	cases := []struct {
		name string
		text string
		want int
	}{
		{"empty", "", 400},
		{"spaces", "   \n\t ", 400},
		{"501 runes", strings.Repeat("é", 501), 400},
		{"501 runes after trim", " " + strings.Repeat("a", 501) + " ", 400},
		{"500 runes", strings.Repeat("é", 500), 200},
		{"500 runes with padding", " " + strings.Repeat("a", 500) + " ", 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			helper := &hbHelper{}
			e, leases := hbServer(helper)
			rec := hbPost(e, hbSayPath("job-1"), map[string]string{"lease_token": hbLease, "text": tc.text})
			if rec.Code != tc.want {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if tc.want == 400 && (leases.calls != 0 || helper.sayCalls != 0) {
				t.Fatalf("lease=%d say=%d on a 400", leases.calls, helper.sayCalls)
			}
		})
	}
	t.Run("invalid utf-8", func(t *testing.T) {
		helper := &hbHelper{}
		e, leases := hbServer(helper)
		// Real invalid bytes (interpreted string), not the text `\xff`, which
		// would be a JSON escape error and prove nothing about UTF-8.
		body := []byte(`{"lease_token":"` + hbLease + `","text":"ab` + "\xff\xfe" + `cd"}`)
		rec := hbPost(e, hbSayPath("job-1"), body)
		if rec.Code != 400 || helper.sayCalls != 0 || leases.calls != 0 {
			t.Fatalf("status=%d say=%d lease=%d", rec.Code, helper.sayCalls, leases.calls)
		}
	})
}

// HB35
func TestHBSayLimitAndBodyCap(t *testing.T) {
	helper := &hbHelper{sayErr: behavior.ErrSessionSayLimit}
	e, _ := hbServer(helper)
	rec := hbPost(e, hbSayPath("job-1"), map[string]string{"lease_token": hbLease, "text": "sixth"})
	if rec.Code != 429 || !strings.Contains(rec.Body.String(), "say limit reached") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	huge := `{"lease_token":"` + hbLease + `","text":"` + strings.Repeat("a", 70<<10) + `"}`
	rec = hbPost(e, hbSayPath("job-1"), huge)
	if rec.Code != 413 {
		t.Fatalf("oversized body status=%d", rec.Code)
	}
	failing := &hbHelper{sayErr: context.DeadlineExceeded}
	e2, _ := hbServer(failing)
	if rec := hbPost(e2, hbSayPath("job-1"), map[string]string{"lease_token": hbLease, "text": "x"}); rec.Code != 500 {
		t.Fatalf("store failure status=%d", rec.Code)
	}
}

// HB36: logs never hold the say text, the CI text or the lease token.
func TestHBSessionHelperLogsHoldNoContent(t *testing.T) {
	var buf bytes.Buffer
	old, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	defer func() { log.SetOutput(old); log.SetFlags(flags) }()
	helper := &hbHelper{ciText: "CI-SECRET-CONTENT FAIL TestPrivate"}
	e, _ := hbServer(helper)
	hbPost(e, hbCIPath("job-1"), map[string]string{"lease_token": hbLease})
	hbPost(e, hbSayPath("job-1"), map[string]string{"lease_token": hbLease, "text": "SAY-SECRET-TEXT"})
	helper.sayErr = behavior.ErrSessionSayLimit
	hbPost(e, hbSayPath("job-1"), map[string]string{"lease_token": hbLease, "text": "SAY-SECRET-TEXT-2"})
	hbPost(e, hbSayPath("job-finished"), map[string]string{"lease_token": hbLease, "text": "SAY-SECRET-TEXT-3"})
	out := buf.String()
	for _, secret := range []string{"SAY-SECRET", "CI-SECRET", "TestPrivate", hbLease, hbDeviceToken} {
		if strings.Contains(out, secret) {
			t.Fatalf("log leaks %q:\n%s", secret, out)
		}
	}
}

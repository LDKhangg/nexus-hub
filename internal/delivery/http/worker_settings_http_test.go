package http

import (
	"bytes"
	"context"
	"encoding/json"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/behavior"
	"github.com/labstack/echo/v4"
)

// wsPollLeases leases one job with fixed settings and records the features.
type wsPollLeases struct {
	behavior.WorkerLeases
	mu       sync.Mutex
	settings behavior.WorkerSettings
	features [][]string
}

func (l *wsPollLeases) LeasePollFeatures(_ context.Context, _ behavior.WorkerDevice, _ time.Time, features []string) (behavior.WorkerLease, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.features = append(l.features, features)
	return behavior.WorkerLease{
		Job:        behavior.WorkerJob{ID: "job-1", WorkspaceID: "ws", ExecutionID: 41, Attempt: 1},
		LeaseToken: "lease-secret-ok", Settings: l.settings,
	}, true, nil
}
func (l *wsPollLeases) PollStart() time.Time         { return time.Now() }
func (l *wsPollLeases) JobsChanged() <-chan struct{} { return make(chan struct{}) }

func wsPoll(t *testing.T, l *wsPollLeases, body string) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	NewWorkerHandler(hbAuth{}, hbAuth{}).WithLeases(l, nil).Register(e)
	req := httptest.NewRequest(stdhttp.MethodPost, "/worker/v1/poll", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+hbDeviceToken)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func wsInt(v int) *int { return &v }

// TC-18 (REQ-2): an old worker body (no features, no new fields) still leases,
// and the response has no settings key.
func TestPollOldWorkerBodyLeasesWithoutSettings(t *testing.T) {
	for _, body := range []string{`{"wait_seconds":0}`, `{}`, `{"wait_seconds":0,"features":["session.v1"]}`} {
		rec := wsPoll(t, &wsPollLeases{}, body)
		if rec.Code != stdhttp.StatusOK {
			t.Fatalf("%s: status %d body %s", body, rec.Code, rec.Body.String())
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		if _, has := raw["settings"]; has {
			t.Fatalf("%s: settings present with none set: %s", body, rec.Body.String())
		}
		if string(raw["lease_token"]) != `"lease-secret-ok"` {
			t.Fatalf("lease token missing: %s", rec.Body.String())
		}
	}
}

// TC-19 (REQ-2): settings appear with only the set codes.
func TestPollResponseSettingsPresentOnlyWhenSet(t *testing.T) {
	l := &wsPollLeases{settings: behavior.WorkerSettings{MaxTurns: wsInt(30)}}
	rec := wsPoll(t, l, `{"wait_seconds":0}`)
	if rec.Code != stdhttp.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var raw map[string]json.RawMessage
	json.Unmarshal(rec.Body.Bytes(), &raw)
	if got := string(raw["settings"]); got != `{"limits_max_turns":30}` {
		t.Fatalf("settings = %s", got)
	}
}

// TC-20 (REQ-2): the response decodes leniently: an older client struct
// without the field, and a newer one with extra fields, both work.
func TestPollResponseDecodesLeniently(t *testing.T) {
	l := &wsPollLeases{settings: behavior.WorkerSettings{ClaudeModel: new(string)}}
	*l.settings.ClaudeModel = "m1"
	rec := wsPoll(t, l, `{"wait_seconds":0}`)
	var old struct {
		JobID      string `json:"job_id"`
		LeaseToken string `json:"lease_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &old); err != nil || old.JobID != "job-1" {
		t.Fatalf("old client: %+v %v", old, err)
	}
	var newer struct {
		Settings map[string]any `json:"settings"`
		Future   map[string]any `json:"future"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &newer); err != nil || newer.Settings["claude_model"] != "m1" {
		t.Fatalf("newer client: %+v %v", newer, err)
	}
	if strings.Contains(rec.Body.String(), "allowed_domains") || strings.Contains(rec.Body.String(), "tools") {
		t.Fatalf("lease carries a field the hub must not control: %s", rec.Body.String())
	}
}

// TC-35 (REQ-2): the feature name a worker sends for settings is accepted by
// the poll handler. The worker advertises behavior.FeatureSettings.
func TestPollAcceptsSettingsFeature(t *testing.T) {
	l := &wsPollLeases{}
	body, _ := json.Marshal(map[string]any{"wait_seconds": 0, "features": []string{behavior.CapabilitySession, behavior.FeatureSettings}})
	rec := wsPoll(t, l, string(body))
	if rec.Code != stdhttp.StatusOK {
		t.Fatalf("poll with %q rejected: %d %s", behavior.FeatureSettings, rec.Code, rec.Body.String())
	}
	if len(l.features) != 1 || len(l.features[0]) != 2 {
		t.Fatalf("features not passed to the store: %v", l.features)
	}
}

package http

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/behavior"
	"github.com/labstack/echo/v4"
)

type gd2LeaseBackend struct {
	behavior.WorkerLeases
	refresh bool
	lease   behavior.WorkerLease
	found   bool
	changed chan struct{}
}

func (b *gd2LeaseBackend) PollStart() time.Time { return time.Now() }
func (b *gd2LeaseBackend) JobsChanged() <-chan struct{} {
	if b.changed == nil {
		b.changed = make(chan struct{})
	}
	return b.changed
}
func (b *gd2LeaseBackend) LeasePoll(context.Context, behavior.WorkerDevice, time.Time) (behavior.WorkerLease, bool, error) {
	return b.lease, b.found, nil
}
func (b *gd2LeaseBackend) RecordTelemetry(context.Context, behavior.WorkerDevice, behavior.WorkerTelemetry) error {
	return nil
}
func (b *gd2LeaseBackend) DeviceHasOpenQuotaRequest(context.Context, string, time.Time) (bool, error) {
	return b.refresh, nil
}
func (b *gd2LeaseBackend) OpenQuotaRequest(context.Context, string, string, behavior.ChatRef) (bool, error) {
	return false, nil
}
func (b *gd2LeaseBackend) PendingQuotaRequests(context.Context, time.Time) ([]behavior.QuotaRequest, error) {
	return nil, nil
}
func (b *gd2LeaseBackend) CloseQuotaRequest(context.Context, int64, bool) error { return nil }

func TestGD2PollQuotaRefreshHeaderOnlyOnNoContent(t *testing.T) {
	cases := []struct {
		name       string
		refresh    bool
		found      bool
		wantStatus int
		wantHeader string
	}{
		{name: "open unseen request", refresh: true, wantStatus: 204, wantHeader: "1"},
		{name: "no request", wantStatus: 204},
		{name: "job response", found: true, wantStatus: 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			backend := &gd2LeaseBackend{refresh: tc.refresh, found: tc.found}
			if tc.found {
				backend.lease = behavior.WorkerLease{LeaseToken: "lease-token", Job: behavior.WorkerJob{ID: "00000000-0000-0000-0000-000000000001", Attempt: 1}}
			}
			h := NewWorkerHandler(phaseFWorkerAuth{}, phaseFWorkerAuth{}).WithLeases(backend, nil)
			h.pollWait = 0
			e := echo.New()
			req := httptest.NewRequest("POST", "/worker/v1/poll", strings.NewReader(`{"wait_seconds":0}`))
			rec := httptest.NewRecorder()
			c := e.NewContext(req, rec)
			c.Set(workerDeviceKey, behavior.WorkerDevice{ID: "device-1", WorkspaceID: "workspace-1", Name: "laptop"})
			if err := h.Poll(c); err != nil {
				t.Fatal(err)
			}
			if rec.Code != tc.wantStatus || rec.Header().Get("X-Nexus-Quota-Refresh") != tc.wantHeader {
				t.Fatalf("status=%d header=%q body=%s", rec.Code, rec.Header().Get("X-Nexus-Quota-Refresh"), rec.Body.String())
			}
		})
	}
}

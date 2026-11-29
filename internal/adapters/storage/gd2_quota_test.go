package storage

import (
	"errors"
	"testing"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/behavior"
)

func TestGD2TelemetryRetainsClaudeSnapshotWhenPollOmitsQuota(t *testing.T) {
	e := newW7(t)
	d, _ := e.enroll(t, workspaceA, "quota-laptop")
	observed := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	sessionReset := observed.Add(2 * time.Hour)
	weeklyReset := observed.Add(6 * 24 * time.Hour)
	workerSeen := observed.Add(-24 * time.Hour)
	full := behavior.WorkerTelemetry{
		State: "idle", Executor: "claude", ClaudeSessionLeftPct: w7I(21), ClaudeSessionResetAt: w7T(sessionReset),
		ClaudeWeeklyLeftPct: w7I(65), ClaudeWeeklyResetAt: w7T(weeklyReset), ClaudeObservedAt: w7T(observed), ClaudeSeenAt: w7T(workerSeen),
	}
	if err := e.s.RecordTelemetry(e.ctx, d, full); err != nil {
		t.Fatal(err)
	}
	first := gd2OneTelemetry(t, e)
	if first.ClaudeSeenAt == nil || first.ClaudeSeenAt.Equal(workerSeen) {
		t.Fatalf("hub did not own seen timestamp: %+v", first)
	}
	e.advance(time.Minute)
	if err := e.s.RecordTelemetry(e.ctx, d, behavior.WorkerTelemetry{State: "busy", Executor: "claude"}); err != nil {
		t.Fatal(err)
	}
	got := gd2OneTelemetry(t, e)
	if got.State != "busy" || got.ClaudeSessionLeftPct == nil || *got.ClaudeSessionLeftPct != 21 || got.ClaudeWeeklyLeftPct == nil || *got.ClaudeWeeklyLeftPct != 65 {
		t.Fatalf("poll erased quota: %+v", got)
	}
	if got.ClaudeSessionResetAt == nil || !got.ClaudeSessionResetAt.Equal(sessionReset) || got.ClaudeWeeklyResetAt == nil || !got.ClaudeWeeklyResetAt.Equal(weeklyReset) || got.ClaudeObservedAt == nil || !got.ClaudeObservedAt.Equal(observed) || got.ClaudeSeenAt == nil || !got.ClaudeSeenAt.Equal(*first.ClaudeSeenAt) {
		t.Fatalf("poll changed retained timestamps: %+v", got)
	}
}

func TestGD2ClaudeSeenChangesOnlyForNewObservation(t *testing.T) {
	e := newW7(t)
	d, _ := e.enroll(t, workspaceA, "seen-laptop")
	observed := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
	write := func(at time.Time, left int64) {
		t.Helper()
		if err := e.s.RecordTelemetry(e.ctx, d, behavior.WorkerTelemetry{State: "idle", Executor: "claude", ClaudeSessionLeftPct: w7I(left), ClaudeObservedAt: w7T(at)}); err != nil {
			t.Fatal(err)
		}
	}
	write(observed, 50)
	first := gd2OneTelemetry(t, e)
	e.advance(time.Minute)
	write(observed, 49)
	same := gd2OneTelemetry(t, e)
	if same.ClaudeSeenAt == nil || first.ClaudeSeenAt == nil || !same.ClaudeSeenAt.Equal(*first.ClaudeSeenAt) {
		t.Fatalf("same observation advanced seen: first=%v same=%v", first.ClaudeSeenAt, same.ClaudeSeenAt)
	}
	e.advance(time.Minute)
	olderPCClock := observed.Add(-time.Hour)
	write(olderPCClock, 48)
	changed := gd2OneTelemetry(t, e)
	if changed.ClaudeSeenAt == nil || !changed.ClaudeSeenAt.After(*same.ClaudeSeenAt) || changed.ClaudeSeenAt.Equal(olderPCClock) {
		t.Fatalf("changed observation did not use hub clock: %+v", changed)
	}
	future := time.Now().Add(6 * time.Minute)
	err := e.s.RecordTelemetry(e.ctx, d, behavior.WorkerTelemetry{State: "idle", ClaudeObservedAt: &future})
	if !errors.Is(err, behavior.ErrInvalid) {
		t.Fatalf("future observation accepted: %v", err)
	}
}

func gd2OneTelemetry(t *testing.T, e *w7Env) behavior.WorkerTelemetry {
	t.Helper()
	recs, err := e.s.ListTelemetry(e.ctx, workspaceA)
	if err != nil || len(recs) != 1 {
		t.Fatalf("telemetry len=%d err=%v", len(recs), err)
	}
	return recs[0].Snapshot
}

func TestGD2QuotaRequestsReusePerChatExpireAndWakePoll(t *testing.T) {
	e := newW7(t)
	d, _ := e.enroll(t, workspaceA, "request-laptop")
	mustExec(t, e.ctx, e.pool, `INSERT INTO integrations(id,workspace_id,platform) VALUES($1,$2,'telegram')`, integrationA, workspaceA)
	chatA := behavior.ChatRef{WorkspaceID: workspaceA, IntegrationID: integrationA, ChatID: 100, ThreadID: 7}
	chatB := behavior.ChatRef{WorkspaceID: workspaceA, IntegrationID: integrationA, ChatID: 101, ThreadID: 7}
	wake := e.s.JobsChanged()
	created, err := e.s.OpenQuotaRequest(e.ctx, workspaceA, d.ID, chatA)
	if err != nil || !created {
		t.Fatalf("first request created=%v err=%v", created, err)
	}
	select {
	case <-wake:
	default:
		t.Fatal("new quota request did not wake waiting poll")
	}
	if created, err = e.s.OpenQuotaRequest(e.ctx, workspaceA, d.ID, chatA); err != nil || created {
		t.Fatalf("duplicate request created=%v err=%v", created, err)
	}
	if created, err = e.s.OpenQuotaRequest(e.ctx, workspaceA, d.ID, chatB); err != nil || !created {
		t.Fatalf("other chat request created=%v err=%v", created, err)
	}
	requests, err := e.s.PendingQuotaRequests(e.ctx, e.clock)
	if err != nil || len(requests) != 2 {
		t.Fatalf("requests len=%d err=%v", len(requests), err)
	}
	mustExec(t, e.ctx, e.pool, `UPDATE worker_quota_requests SET requested_at=now()-interval '121 seconds' WHERE chat_id=$1`, chatA.ChatID)
	if created, err = e.s.OpenQuotaRequest(e.ctx, workspaceA, d.ID, chatA); err != nil || !created {
		t.Fatalf("expired request was reused: created=%v err=%v", created, err)
	}
	refresh, err := e.s.DeviceHasOpenQuotaRequest(e.ctx, d.ID, time.Now())
	if err != nil || !refresh {
		t.Fatalf("device refresh=%v err=%v", refresh, err)
	}
}

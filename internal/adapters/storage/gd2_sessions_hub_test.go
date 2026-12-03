package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/behavior"
)

const (
	gd2SessionA = "019a6690-abcd-7000-8000-000000000081"
	gd2SessionB = "019a6690-abcd-7000-8000-000000000082"
)

func gd2OpenSession(t *testing.T, ctx context.Context, store *WorkSessionStore, id string, thread int64) behavior.WorkSession {
	t.Helper()
	s, err := store.Open(ctx, behavior.WorkSession{
		ID: id, WorkspaceID: workspaceA, ChatID: 71, ThreadID: thread,
		Repo: "acme/api", Name: "test", Branch: "nexus/session-test-abcdef",
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TC-28, TC-29 (REQ-7): session jobs require a poll-time session.v1 feature.
// Racing capable devices lease once, and that lease atomically pins both the
// session and the job to the winner.
func TestGD2SessionLeaseFeatureGateAndAtomicPin(t *testing.T) {
	e := newW7(t)
	sessions, err := NewWorkSessionStore(e.pool)
	if err != nil {
		t.Fatal(err)
	}
	gd2OpenSession(t, e.ctx, sessions, gd2SessionA, 81)
	payload, err := json.Marshal(map[string]any{
		"repo":    "acme/api",
		"mode":    "run",
		"session": behavior.SessionPayload{Key: gd2SessionA, Branch: "nexus/session-test-abcdef"},
	})
	if err != nil {
		t.Fatal(err)
	}
	job, err := e.s.CreateSessionJob(e.ctx, workspaceA, 0, "session-run", []string{behavior.CapabilitySession}, payload, "")
	if err != nil {
		t.Fatal(err)
	}
	old, _ := e.enroll(t, workspaceA, "old", behavior.CapabilitySession)
	if _, ok, err := e.s.LeasePollFeatures(e.ctx, old, e.clock, nil); err != nil || ok {
		t.Fatalf("old worker leased session job: ok=%v err=%v", ok, err)
	}
	a, _ := e.enroll(t, workspaceA, "a")
	b, _ := e.enroll(t, workspaceA, "b")
	type result struct {
		device behavior.WorkerDevice
		lease  behavior.WorkerLease
		ok     bool
		err    error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, device := range []behavior.WorkerDevice{a, b} {
		go func(d behavior.WorkerDevice) {
			<-start
			lease, ok, leaseErr := e.s.LeasePollFeatures(e.ctx, d, e.clock, []string{behavior.CapabilitySession})
			results <- result{device: d, lease: lease, ok: ok, err: leaseErr}
		}(device)
	}
	close(start)
	wins := 0
	winner := ""
	for i := 0; i < 2; i++ {
		got := <-results
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.ok {
			wins++
			winner = got.device.ID
			if got.lease.Job.ID != job.ID {
				t.Fatalf("lease=%+v device=%s", got.lease.Job, got.device.ID)
			}
		}
	}
	if wins != 1 {
		t.Fatalf("lease winners=%d", wins)
	}
	stored, err := sessions.ByTopic(e.ctx, workspaceA, 71, 81)
	if err != nil || stored.DeviceID != winner {
		t.Fatalf("session device=%q winner=%q err=%v", stored.DeviceID, winner, err)
	}
	var pinned string
	if err := e.pool.QueryRow(e.ctx, `SELECT pinned_device_id::text FROM worker_jobs WHERE id=$1`, job.ID).Scan(&pinned); err != nil || pinned != winner {
		t.Fatalf("job pin=%q winner=%q err=%v", pinned, winner, err)
	}
}

// TC-31 (REQ-7): executor resume ids accept only the schema allowlist, stay
// on work_sessions, and never appear in unrelated job columns.
func TestGD2SessionExecutorIDValidationAndStorage(t *testing.T) {
	e := newW7(t)
	store, err := NewWorkSessionStore(e.pool)
	if err != nil {
		t.Fatal(err)
	}
	gd2OpenSession(t, e.ctx, store, gd2SessionA, 82)
	device, _ := e.enroll(t, workspaceA, "pin")
	if err := store.SetResult(e.ctx, workspaceA, gd2SessionA, "resume_OK-123", device.ID); err != nil {
		t.Fatal(err)
	}
	got, err := store.ByTopic(e.ctx, workspaceA, 71, 82)
	if err != nil || got.ExecutorSessionID != "resume_OK-123" || got.DeviceID != device.ID {
		t.Fatalf("session=%+v err=%v", got, err)
	}
	if err := store.SetResult(e.ctx, workspaceA, gd2SessionA, "bad value with spaces", device.ID); err == nil {
		t.Fatal("invalid executor session id accepted")
	}
	var count int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM worker_jobs WHERE payload::text LIKE '%resume_OK-123%'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("executor id leaked to jobs count=%d err=%v", count, err)
	}
}

func gd2SeedExecutions(t *testing.T, e *w7Env, n int) []int64 {
	t.Helper()
	var behaviorID, versionID int64
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO behaviors(workspace_id,name,status,draft) VALUES($1,'gd2-lock','enabled','{}') RETURNING id`, workspaceA).Scan(&behaviorID); err != nil {
		t.Fatal(err)
	}
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO behavior_versions(workspace_id,behavior_id,version,document) VALUES($1,$2,1,'{}') RETURNING id`, workspaceA, behaviorID).Scan(&versionID); err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, n)
	for i := range ids {
		q := `INSERT INTO workflow_executions(workspace_id,behavior_version_id,trigger_key,correlation_id,state,definition,source_kind,source_id,operation_key)
		      VALUES($1,$2,$3,gen_random_uuid(),'RECEIVED','{}','test','test','test') RETURNING id`
		if err := e.pool.QueryRow(e.ctx, q, workspaceA, versionID, fmt.Sprintf("gd2-lock-%d", i)).Scan(&ids[i]); err != nil {
			t.Fatal(err)
		}
	}
	return ids
}

// TC-32 (REQ-5, REQ-6): concurrent LockForStart calls serialize on the row.
// Exactly one execution is installed and all losing callbacks remain uncalled.
func TestGD2SessionLockForStartConcurrentSingleWinner(t *testing.T) {
	e := newW7(t)
	store, err := NewWorkSessionStore(e.pool)
	if err != nil {
		t.Fatal(err)
	}
	gd2OpenSession(t, e.ctx, store, gd2SessionA, 83)
	ids := gd2SeedExecutions(t, e, 8)
	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins, busy, callbacks := 0, 0, 0
	for _, id := range ids {
		id := id
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, lockErr := store.LockForStart(e.ctx, workspaceA, gd2SessionA, func(behavior.WorkSession) (int64, error) {
				mu.Lock()
				callbacks++
				mu.Unlock()
				return id, nil
			})
			mu.Lock()
			defer mu.Unlock()
			if lockErr == nil {
				wins++
			} else if errors.Is(lockErr, behavior.ErrSessionBusy) {
				busy++
			} else {
				t.Errorf("lock error: %v", lockErr)
			}
		}()
	}
	close(start)
	wg.Wait()
	if wins != 1 || busy != len(ids)-1 || callbacks != 1 {
		t.Fatalf("wins=%d busy=%d callbacks=%d", wins, busy, callbacks)
	}
	got, err := store.ByTopic(e.ctx, workspaceA, 71, 83)
	if err != nil || got.CurrentExecutionID == 0 {
		t.Fatalf("session=%+v err=%v", got, err)
	}
}

// TC-16, TC-30 (REQ-5, REQ-7): close completion and expiry are durable;
// expiry ignores recently active sessions and closes only older closing rows.
func TestGD2SessionCloseCompletionAndExpiry(t *testing.T) {
	e := newW7(t)
	store, err := NewWorkSessionStore(e.pool)
	if err != nil {
		t.Fatal(err)
	}
	gd2OpenSession(t, e.ctx, store, gd2SessionA, 84)
	gd2OpenSession(t, e.ctx, store, gd2SessionB, 85)
	if err := store.Close(e.ctx, workspaceA, gd2SessionA, true); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(e.ctx, workspaceA, gd2SessionA, false); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(e.ctx, workspaceA, gd2SessionB, true); err != nil {
		t.Fatal(err)
	}
	mustExec(t, e.ctx, e.pool, `UPDATE work_sessions SET updated_at=$1 WHERE id=$2`, time.Now().Add(-25*time.Hour), gd2SessionB)
	n, err := store.CloseExpired(e.ctx, time.Now().Add(-24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("closed=%d err=%v", n, err)
	}
	a, err := store.ByTopic(e.ctx, workspaceA, 71, 84)
	if err != nil || a.State != behavior.WorkSessionClosed {
		t.Fatalf("completed close=%+v err=%v", a, err)
	}
	b, err := store.ByTopic(e.ctx, workspaceA, 71, 85)
	if err != nil || b.State != behavior.WorkSessionClosed {
		t.Fatalf("expired close=%+v err=%v", b, err)
	}
}

// TC-F6 (REQ-5, REQ-11): BeginClose and LockForStart serialize on the same
// row. Once closing wins, no later start callback can install new work.
func TestGD2SessionBeginCloseRacesLockForStart(t *testing.T) {
	e := newW7(t)
	store, err := NewWorkSessionStore(e.pool)
	if err != nil {
		t.Fatal(err)
	}
	gd2OpenSession(t, e.ctx, store, gd2SessionA, 86)
	executionID := gd2SeedExecutions(t, e, 1)[0]
	start := make(chan struct{})
	var wg sync.WaitGroup
	var callback bool
	var startErr, closeErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, startErr = store.LockForStart(e.ctx, workspaceA, gd2SessionA, func(behavior.WorkSession) (int64, error) {
			callback = true
			return executionID, nil
		})
	}()
	go func() {
		defer wg.Done()
		<-start
		_, closeErr = store.BeginClose(e.ctx, workspaceA, gd2SessionA)
	}()
	close(start)
	wg.Wait()
	if closeErr != nil || (startErr != nil && !errors.Is(startErr, behavior.ErrSessionBusy)) {
		t.Fatalf("start err=%v close err=%v", startErr, closeErr)
	}
	got, err := store.ByTopic(e.ctx, workspaceA, 71, 86)
	if err != nil || got.State != behavior.WorkSessionClosing || (callback != (startErr == nil)) {
		t.Fatalf("session=%+v callback=%v start err=%v lookup err=%v", got, callback, startErr, err)
	}
	called := false
	if _, err := store.LockForStart(e.ctx, workspaceA, gd2SessionA, func(behavior.WorkSession) (int64, error) {
		called = true
		return executionID, nil
	}); !errors.Is(err, behavior.ErrSessionBusy) || called {
		t.Fatalf("post-close start err=%v callback=%v", err, called)
	}
}

func gd2SessionPayload(t *testing.T, mode, sessionID string) json.RawMessage {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"repo": "acme/api", "mode": mode,
		"session": behavior.SessionPayload{Key: sessionID, Branch: "nexus/session-test-abcdef"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func gd2ReportSessionResult(t *testing.T, e *w7Env, job behavior.WorkerJob, status string) {
	t.Helper()
	device, _ := e.enroll(t, workspaceA, "session-worker-"+job.ID[:8], behavior.CapabilitySession)
	lease, ok, err := e.s.LeasePollFeatures(e.ctx, device, e.clock, []string{behavior.CapabilitySession})
	if err != nil || !ok || lease.Job.ID != job.ID {
		t.Fatalf("lease=%+v ok=%v err=%v", lease.Job, ok, err)
	}
	result := behavior.WorkerResult{Status: status, ReasonCode: "close_result", Summary: "done", Branch: "nexus/session-test-abcdef", TestOutcome: "not_run", ExecutorSessionID: "resume_after"}
	if _, _, err := e.s.ReportResult(e.ctx, device, job.ID, lease.LeaseToken, "session-result", result); err != nil {
		t.Fatal(err)
	}
}

func gd2InterruptSessionJob(t *testing.T, e *w7Env, job behavior.WorkerJob) {
	t.Helper()
	device, _ := e.enroll(t, workspaceA, "session-worker-"+job.ID[:8], behavior.CapabilitySession)
	lease, ok, err := e.s.LeasePollFeatures(e.ctx, device, e.clock, []string{behavior.CapabilitySession})
	if err != nil || !ok || lease.Job.ID != job.ID {
		t.Fatalf("lease=%+v ok=%v err=%v", lease.Job, ok, err)
	}
	e.advance(11 * time.Minute)
	if n, err := e.s.ExpireLeases(e.ctx); err != nil || n != 1 {
		t.Fatalf("expired=%d err=%v", n, err)
	}
}

// TC-F9c (REQ-5): replaying the first result for a finished close job returns
// the stored result without announcing a second finished transition.
func TestGD2SessionDuplicateCloseResultNotifiesFinishedOnce(t *testing.T) {
	e := newW7(t)
	store, err := NewWorkSessionStore(e.pool)
	if err != nil {
		t.Fatal(err)
	}
	gd2OpenSession(t, e.ctx, store, gd2SessionA, 92)
	if _, err := store.BeginClose(e.ctx, workspaceA, gd2SessionA); err != nil {
		t.Fatal(err)
	}
	job, created, err := e.s.EnsureSessionCloseJob(e.ctx, workspaceA, 0, "session-close", []string{behavior.CapabilitySession}, gd2SessionPayload(t, "close", gd2SessionA), "", gd2SessionA)
	if err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	observer := &phase12Observer{}
	e.s.SetObserver(observer)
	device, _ := e.enroll(t, workspaceA, "session-result-replay", behavior.CapabilitySession)
	lease, ok, err := e.s.LeasePollFeatures(e.ctx, device, e.clock, []string{behavior.CapabilitySession})
	if err != nil || !ok || lease.Job.ID != job.ID {
		t.Fatalf("lease=%+v ok=%v err=%v", lease.Job, ok, err)
	}
	result := behavior.WorkerResult{Status: behavior.WorkerStatusFailed, ReasonCode: "close_result", Summary: "failed", Branch: "nexus/session-test-abcdef", TestOutcome: "not_run", ExecutorSessionID: "resume_after"}
	if _, duplicate, err := e.s.ReportResult(e.ctx, device, job.ID, lease.LeaseToken, "close-result", result); err != nil || duplicate {
		t.Fatalf("first duplicate=%v err=%v", duplicate, err)
	}
	if _, duplicate, err := e.s.ReportResult(e.ctx, device, job.ID, lease.LeaseToken, "close-result", result); err != nil || !duplicate {
		t.Fatalf("replay duplicate=%v err=%v", duplicate, err)
	}
	if got := observer.finished(behavior.WorkerJobFailed)[job.ID]; got != 1 {
		t.Fatalf("finished notices=%d", got)
	}
}

// TC-F7 (REQ-11): finishing session work preserves the last execution. Route
// history still resolves an older execution after a later execution replaces it.
func TestGD2SessionFinishPreservesLastExecutionAndRouteLookup(t *testing.T) {
	e := newW7(t)
	store, err := NewWorkSessionStore(e.pool)
	if err != nil {
		t.Fatal(err)
	}
	gd2OpenSession(t, e.ctx, store, gd2SessionA, 87)
	ids := gd2SeedExecutions(t, e, 2)
	if _, err := store.LockForStart(e.ctx, workspaceA, gd2SessionA, func(behavior.WorkSession) (int64, error) { return ids[0], nil }); err != nil {
		t.Fatal(err)
	}
	mustExec(t, e.ctx, e.pool, `INSERT INTO worker_task_routes(workspace_id,execution_id,integration_id,chat_id,thread_id,repo,session_id,mode) VALUES($1,$2,$3,71,87,'acme/api',$4,'run')`, workspaceA, ids[0], integrationA, gd2SessionA)
	job, err := e.s.CreateSessionJob(e.ctx, workspaceA, ids[0], "run_01", []string{behavior.CapabilitySession}, gd2SessionPayload(t, "run", gd2SessionA), "")
	if err != nil {
		t.Fatal(err)
	}
	gd2ReportSessionResult(t, e, job, behavior.WorkerStatusSucceeded)
	got, err := store.ByTopic(e.ctx, workspaceA, 71, 87)
	if err != nil || got.CurrentExecutionID != ids[0] {
		t.Fatalf("after finish=%+v err=%v", got, err)
	}
	mustExec(t, e.ctx, e.pool, `UPDATE workflow_executions SET state='COMPLETED', finished_at=now() WHERE id=$1`, ids[0])
	if _, err := store.LockForStart(e.ctx, workspaceA, gd2SessionA, func(behavior.WorkSession) (int64, error) { return ids[1], nil }); err != nil {
		t.Fatal(err)
	}
	old, err := store.SessionForExecution(e.ctx, workspaceA, ids[0])
	if err != nil || old.ID != gd2SessionA {
		t.Fatalf("old route session=%+v err=%v", old, err)
	}
}

// TC-F8 (REQ-5, REQ-11): only a successful close result closes a session.
// Failed and interrupted results retain closing state, branch, and execution.
func TestGD2SessionCloseResultStateTransitions(t *testing.T) {
	for _, tc := range []struct {
		status, want string
	}{
		{behavior.WorkerStatusSucceeded, behavior.WorkSessionClosed},
		{behavior.WorkerStatusFailed, behavior.WorkSessionClosing},
		{behavior.WorkerJobInterrupted, behavior.WorkSessionClosing},
	} {
		t.Run(tc.status, func(t *testing.T) {
			e := newW7(t)
			store, err := NewWorkSessionStore(e.pool)
			if err != nil {
				t.Fatal(err)
			}
			gd2OpenSession(t, e.ctx, store, gd2SessionA, 88)
			executionID := gd2SeedExecutions(t, e, 1)[0]
			if _, err := store.LockForStart(e.ctx, workspaceA, gd2SessionA, func(behavior.WorkSession) (int64, error) { return executionID, nil }); err != nil {
				t.Fatal(err)
			}
			if _, err := store.BeginClose(e.ctx, workspaceA, gd2SessionA); err != nil {
				t.Fatal(err)
			}
			job, created, err := e.s.EnsureSessionCloseJob(e.ctx, workspaceA, 0, "session-close", []string{behavior.CapabilitySession}, gd2SessionPayload(t, "close", gd2SessionA), "", gd2SessionA)
			if err != nil || !created {
				t.Fatalf("created=%v err=%v", created, err)
			}
			if tc.status == behavior.WorkerJobInterrupted {
				gd2InterruptSessionJob(t, e, job)
			} else {
				gd2ReportSessionResult(t, e, job, tc.status)
			}
			got, err := store.ByTopic(e.ctx, workspaceA, 71, 88)
			if err != nil || got.State != tc.want || got.Branch != "nexus/session-test-abcdef" || got.CurrentExecutionID != executionID {
				t.Fatalf("session=%+v err=%v", got, err)
			}
		})
	}
}

// TC-F10 (REQ-5): concurrent close requests create one unfinished job. Once
// that job is terminal, concurrent retries create exactly one replacement.
func TestGD2SessionCloseJobConcurrentDedupeAndRetry(t *testing.T) {
	e := newW7(t)
	store, err := NewWorkSessionStore(e.pool)
	if err != nil {
		t.Fatal(err)
	}
	gd2OpenSession(t, e.ctx, store, gd2SessionA, 91)
	if _, err := store.BeginClose(e.ctx, workspaceA, gd2SessionA); err != nil {
		t.Fatal(err)
	}
	payload := gd2SessionPayload(t, "close", gd2SessionA)
	createBatch := func() (int, behavior.WorkerJob) {
		start := make(chan struct{})
		type result struct {
			job     behavior.WorkerJob
			created bool
		}
		results := make(chan result, 8)
		for i := 0; i < 8; i++ {
			go func() {
				<-start
				job, created, err := e.s.EnsureSessionCloseJob(e.ctx, workspaceA, 0, "session-close", []string{behavior.CapabilitySession}, payload, "", gd2SessionA)
				if err != nil {
					t.Errorf("ensure: %v", err)
				}
				results <- result{job: job, created: created}
			}()
		}
		close(start)
		created := 0
		var createdJob behavior.WorkerJob
		for i := 0; i < 8; i++ {
			result := <-results
			if result.created {
				created++
				createdJob = result.job
			}
		}
		return created, createdJob
	}
	created, first := createBatch()
	if created != 1 {
		t.Fatalf("first batch created=%d", created)
	}
	gd2ReportSessionResult(t, e, first, behavior.WorkerStatusFailed)
	created, _ = createBatch()
	if created != 1 {
		t.Fatalf("retry batch created=%d", created)
	}
	var count int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM worker_jobs WHERE step_id='session-close'`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("jobs=%d err=%v", count, err)
	}
}

// TC-F11 (REQ-5): the 24-hour sweep closes an old failed-closing session,
// but leaves a recent failed-closing session available for retry.
func TestGD2SessionSweepClosesOnlyOldFailedClosingRows(t *testing.T) {
	e := newW7(t)
	store, err := NewWorkSessionStore(e.pool)
	if err != nil {
		t.Fatal(err)
	}
	gd2OpenSession(t, e.ctx, store, gd2SessionA, 89)
	gd2OpenSession(t, e.ctx, store, gd2SessionB, 90)
	for _, id := range []string{gd2SessionA, gd2SessionB} {
		if _, err := store.BeginClose(e.ctx, workspaceA, id); err != nil {
			t.Fatal(err)
		}
		job, created, err := e.s.EnsureSessionCloseJob(e.ctx, workspaceA, 0, "session-close", []string{behavior.CapabilitySession}, gd2SessionPayload(t, "close", id), "", id)
		if err != nil || !created {
			t.Fatalf("session=%s created=%v err=%v", id, created, err)
		}
		gd2ReportSessionResult(t, e, job, behavior.WorkerStatusFailed)
	}
	mustExec(t, e.ctx, e.pool, `UPDATE work_sessions SET updated_at=$1 WHERE id=$2`, time.Now().Add(-25*time.Hour), gd2SessionA)
	n, err := store.CloseExpired(e.ctx, time.Now().Add(-24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("closed=%d err=%v", n, err)
	}
	old, _ := store.ByTopic(e.ctx, workspaceA, 71, 89)
	recent, _ := store.ByTopic(e.ctx, workspaceA, 71, 90)
	if old.State != behavior.WorkSessionClosed || recent.State != behavior.WorkSessionClosing {
		t.Fatalf("old=%s recent=%s", old.State, recent.State)
	}
}

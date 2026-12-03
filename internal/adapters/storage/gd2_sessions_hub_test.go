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

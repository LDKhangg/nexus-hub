package storage

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/behavior"
)

func wsS(v string) *string { return &v }
func wsI(v int) *int       { return &v }

func (e *w7Env) auditRows(t *testing.T, devID string) [][3]any {
	t.Helper()
	rows, err := e.pool.Query(e.ctx, `SELECT key_code, old_value, new_value FROM worker_settings_audit WHERE device_id=$1 ORDER BY id`, devID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out [][3]any
	for rows.Next() {
		var k string
		var o, n *string
		if err := rows.Scan(&k, &o, &n); err != nil {
			t.Fatal(err)
		}
		out = append(out, [3]any{k, o, n})
	}
	return out
}

func str(p *string) string {
	if p == nil {
		return "<null>"
	}
	return *p
}

// TC-1 (REQ-1): migration objects exist with the documented defaults.
func TestSettingsMigrationSchema(t *testing.T) {
	e := newW7(t)
	d, _ := e.enroll(t, workspaceA, "pc")
	var features string
	if err := e.pool.QueryRow(e.ctx, `SELECT features::text FROM worker_devices WHERE id=$1`, d.ID).Scan(&features); err != nil || features != "[]" {
		t.Fatalf("features default %q %v", features, err)
	}
	mustExec(t, e.ctx, e.pool, `INSERT INTO worker_device_settings(device_id, workspace_id, updated_by) VALUES($1,$2,'t')`, d.ID, workspaceA)
	var settings string
	if err := e.pool.QueryRow(e.ctx, `SELECT settings::text FROM worker_device_settings WHERE device_id=$1`, d.ID).Scan(&settings); err != nil || settings != "{}" {
		t.Fatalf("settings default %q %v", settings, err)
	}
	var n int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM worker_settings_audit`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("audit table: %d %v", n, err)
	}
}

// TC-2 (REQ-1): the CHECK constraints reject oversize or wrong-shaped data.
func TestSettingsMigrationChecks(t *testing.T) {
	e := newW7(t)
	d, _ := e.enroll(t, workspaceA, "pc")
	mustExec(t, e.ctx, e.pool, `INSERT INTO worker_device_settings(device_id, workspace_id, updated_by) VALUES($1,$2,'t')`, d.ID, workspaceA)
	fails := func(name, sql string, args ...any) {
		t.Helper()
		if _, err := e.pool.Exec(e.ctx, sql, args...); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	works := func(name, sql string, args ...any) {
		t.Helper()
		if _, err := e.pool.Exec(e.ctx, sql, args...); err != nil {
			t.Fatalf("%s: rejected: %v", name, err)
		}
	}
	upd := `UPDATE worker_device_settings SET settings=$2::jsonb WHERE device_id=$1`
	fails("settings array", upd, d.ID, `[]`)
	fails("settings scalar", upd, d.ID, `"x"`)
	fails("settings > 2048", `UPDATE worker_device_settings SET settings=jsonb_build_object('k', repeat('a',2100)) WHERE device_id=$1`, d.ID)
	works("settings small", upd, d.ID, `{"limits_max_turns":5}`)
	fails("features object", `UPDATE worker_devices SET features='{}'::jsonb WHERE id=$1`, d.ID)
	fails("features > 1024", `UPDATE worker_devices SET features=to_jsonb(array_fill('abcdefgh'::text, ARRAY[200])) WHERE id=$1`, d.ID)
	works("features ok", `UPDATE worker_devices SET features='["a"]'::jsonb WHERE id=$1`, d.ID)
	ins := `INSERT INTO worker_settings_audit(workspace_id, device_id, key_code, old_value, new_value, actor) VALUES($1,$2,$3,$4,$5,'a')`
	for _, k := range []string{"Bad-Key", "1abc", "", strings.Repeat("a", 65), "has space"} {
		fails("key_code "+k, ins, workspaceA, d.ID, k, nil, nil)
	}
	works("key_code 64", ins, workspaceA, d.ID, strings.Repeat("a", 64), nil, nil)
	works("value 128", ins, workspaceA, d.ID, "claude_model", strings.Repeat("v", 128), strings.Repeat("v", 128))
	fails("old 129", ins, workspaceA, d.ID, "claude_model", strings.Repeat("v", 129), nil)
	fails("new 129", ins, workspaceA, d.ID, "claude_model", nil, strings.Repeat("v", 129))
}

// TC-3 (REQ-1): the Down section drops exactly the new objects. Run inside a
// transaction that is rolled back, so the shared test schema stays intact.
func TestSettingsMigrationDownDropsObjects(t *testing.T) {
	e := newW7(t)
	_, file, _, _ := runtime.Caller(0)
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(file), "../../../db/migrations/00046_worker_settings.sql"))
	if err != nil {
		t.Fatal(err)
	}
	_, down, ok := strings.Cut(string(raw), "-- +goose Down")
	if !ok {
		t.Fatal("no Down section")
	}
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(e.ctx)
	if _, err := tx.Exec(e.ctx, down); err != nil {
		t.Fatalf("down failed: %v", err)
	}
	for _, table := range []string{"worker_device_settings", "worker_settings_audit"} {
		var reg *string
		if err := tx.QueryRow(e.ctx, `SELECT to_regclass('public.'||$1)::text`, table).Scan(&reg); err != nil || reg != nil {
			t.Fatalf("%s still exists after down: %v %v", table, reg, err)
		}
	}
	var n int
	if err := tx.QueryRow(e.ctx, `SELECT count(*) FROM information_schema.columns WHERE table_name='worker_devices' AND column_name='features'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("features column remains: %d %v", n, err)
	}
	if err := tx.QueryRow(e.ctx, `SELECT count(*) FROM information_schema.columns WHERE table_name='worker_devices' AND column_name='capabilities'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("down damaged other columns: %d %v", n, err)
	}
}

// TC-4 (REQ-1): revoke deletes settings; the same name enrolls again empty;
// a name resolves only the active device.
func TestRevokeDeletesSettingsReenrollEmpty(t *testing.T) {
	e := newW7(t)
	d, _ := e.enroll(t, workspaceA, "pc")
	if _, err := e.s.SetDeviceSetting(e.ctx, workspaceA, "pc", "limits_max_turns", wsS("30"), "owner"); err != nil {
		t.Fatal(err)
	}
	if err := e.s.RevokeDevice(e.ctx, workspaceA, "pc"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM worker_device_settings WHERE device_id=$1`, d.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("settings row after revoke: %d %v", n, err)
	}
	if _, _, err := e.s.DeviceSettings(e.ctx, workspaceA, "pc"); !errors.Is(err, behavior.ErrWorkerDeviceNotFound) {
		t.Fatalf("revoked name resolves: %v", err)
	}
	if _, err := e.s.SetDeviceSetting(e.ctx, workspaceA, "pc", "limits_max_turns", wsS("5"), "owner"); !errors.Is(err, behavior.ErrWorkerDeviceNotFound) {
		t.Fatalf("set on revoked device: %v", err)
	}
	d2, _ := e.enroll(t, workspaceA, "pc")
	dev, st, err := e.s.DeviceSettings(e.ctx, workspaceA, "pc")
	if err != nil || dev.ID != d2.ID || dev.ID == d.ID || !st.IsZero() {
		t.Fatalf("re-enrolled device: %+v %+v %v", dev, st, err)
	}
	if _, _, err := e.s.DeviceSettings(e.ctx, workspaceB, "pc"); !errors.Is(err, behavior.ErrWorkerDeviceNotFound) {
		t.Fatalf("name resolved in another workspace: %v", err)
	}
}

// TC-10 (REQ-4): audit row on change only.
func TestSetDeviceSettingAuditOnChangeOnly(t *testing.T) {
	e := newW7(t)
	d, _ := e.enroll(t, workspaceA, "pc")
	old, err := e.s.SetDeviceSetting(e.ctx, workspaceA, "pc", "limits_max_turns", wsS("30"), "telegram:5")
	if err != nil || old != nil {
		t.Fatalf("first set: %v %v", old, err)
	}
	rows := e.auditRows(t, d.ID)
	if len(rows) != 1 || rows[0][0] != "limits_max_turns" || str(rows[0][1].(*string)) != "<null>" || str(rows[0][2].(*string)) != "30" {
		t.Fatalf("audit after first set: %v", rows)
	}
	var actor string
	e.pool.QueryRow(e.ctx, `SELECT actor FROM worker_settings_audit WHERE device_id=$1`, d.ID).Scan(&actor)
	if actor != "telegram:5" {
		t.Fatalf("actor %q", actor)
	}
	var updated1 string
	e.pool.QueryRow(e.ctx, `SELECT updated_at::text FROM worker_device_settings WHERE device_id=$1`, d.ID).Scan(&updated1)
	old, err = e.s.SetDeviceSetting(e.ctx, workspaceA, "pc", "limits_max_turns", wsS("30"), "telegram:5")
	if err != nil || old == nil || *old != "30" {
		t.Fatalf("same value: %v %v", old, err)
	}
	if got := len(e.auditRows(t, d.ID)); got != 1 {
		t.Fatalf("same value wrote audit: %d rows", got)
	}
	var updated2 string
	e.pool.QueryRow(e.ctx, `SELECT updated_at::text FROM worker_device_settings WHERE device_id=$1`, d.ID).Scan(&updated2)
	if updated1 != updated2 {
		t.Fatal("same value rewrote the settings row")
	}
	old, err = e.s.SetDeviceSetting(e.ctx, workspaceA, "pc", "limits_max_turns", wsS("40"), "telegram:5")
	if err != nil || old == nil || *old != "30" {
		t.Fatalf("change: %v %v", old, err)
	}
	rows = e.auditRows(t, d.ID)
	if len(rows) != 2 || str(rows[1][1].(*string)) != "30" || str(rows[1][2].(*string)) != "40" {
		t.Fatalf("audit after change: %v", rows)
	}
	_, st, _ := e.s.DeviceSettings(e.ctx, workspaceA, "pc")
	if st.MaxTurns == nil || *st.MaxTurns != 40 {
		t.Fatalf("stored %+v", st)
	}
}

// TC-11 (REQ-5): unset audits new=null; repeated unset and unset of a key
// never set write nothing.
func TestUnsetAuditAndIdempotent(t *testing.T) {
	e := newW7(t)
	d, _ := e.enroll(t, workspaceA, "pc")
	if old, err := e.s.SetDeviceSetting(e.ctx, workspaceA, "pc", "claude_model", nil, "o"); err != nil || old != nil {
		t.Fatalf("unset never-set: %v %v", old, err)
	}
	if len(e.auditRows(t, d.ID)) != 0 {
		t.Fatal("unset of never-set key audited")
	}
	e.s.SetDeviceSetting(e.ctx, workspaceA, "pc", "claude_model", wsS("m1"), "o")
	e.s.SetDeviceSetting(e.ctx, workspaceA, "pc", "limits_max_turns", wsS("7"), "o")
	old, err := e.s.SetDeviceSetting(e.ctx, workspaceA, "pc", "claude_model", nil, "o")
	if err != nil || old == nil || *old != "m1" {
		t.Fatalf("unset: %v %v", old, err)
	}
	rows := e.auditRows(t, d.ID)
	last := rows[len(rows)-1]
	if len(rows) != 3 || last[0] != "claude_model" || str(last[1].(*string)) != "m1" || last[2].(*string) != nil {
		t.Fatalf("audit: %v", rows)
	}
	if _, err := e.s.SetDeviceSetting(e.ctx, workspaceA, "pc", "claude_model", nil, "o"); err != nil {
		t.Fatal(err)
	}
	if len(e.auditRows(t, d.ID)) != 3 {
		t.Fatal("second unset audited")
	}
	_, st, _ := e.s.DeviceSettings(e.ctx, workspaceA, "pc")
	if st.ClaudeModel != nil || st.MaxTurns == nil || *st.MaxTurns != 7 {
		t.Fatalf("unset touched the wrong key: %+v", st)
	}
}

// TC-12 (REQ-4): invalid input stores nothing and audits nothing.
func TestSetDeviceSettingInvalidStoresNothing(t *testing.T) {
	e := newW7(t)
	d, _ := e.enroll(t, workspaceA, "pc")
	gone, _ := e.enroll(t, workspaceA, "gone")
	e.s.RevokeDevice(e.ctx, workspaceA, "gone")
	_ = gone
	type try struct {
		name, device, code string
		value              *string
		want               error
	}
	for _, c := range []try{
		{"zero", "pc", "limits_max_turns", wsS("0"), behavior.ErrInvalid},
		{"too big", "pc", "limits_wall_minutes", wsS("1441"), behavior.ErrInvalid},
		{"text", "pc", "limits_max_turns", wsS("abc"), behavior.ErrInvalid},
		{"plus", "pc", "limits_max_turns", wsS("+5"), behavior.ErrInvalid},
		{"model", "pc", "claude_model", wsS("bad model"), behavior.ErrInvalid},
		{"unknown code", "pc", "tools", wsS("x"), behavior.ErrInvalid},
		{"dotted code", "pc", "limits.max_turns", wsS("5"), behavior.ErrInvalid},
		{"unknown device", "ghost", "limits_max_turns", wsS("5"), behavior.ErrWorkerDeviceNotFound},
		{"revoked device", "gone", "limits_max_turns", wsS("5"), behavior.ErrWorkerDeviceNotFound},
	} {
		if _, err := e.s.SetDeviceSetting(e.ctx, workspaceA, c.device, c.code, c.value, "o"); !errors.Is(err, c.want) {
			t.Fatalf("%s: err %v want %v", c.name, err, c.want)
		}
	}
	var n int
	e.pool.QueryRow(e.ctx, `SELECT count(*) FROM worker_device_settings`).Scan(&n)
	if n != 0 || len(e.auditRows(t, d.ID)) != 0 {
		t.Fatalf("rows stored after errors: settings=%d", n)
	}
	var total int
	e.pool.QueryRow(e.ctx, `SELECT count(*) FROM worker_settings_audit`).Scan(&total)
	if total != 0 {
		t.Fatalf("audit rows after errors: %d", total)
	}
}

// TC-13 (REQ-4): two owners set different keys at once; both survive.
func TestSetDeviceSettingConcurrentKeysBothKept(t *testing.T) {
	e := newW7(t)
	d, _ := e.enroll(t, workspaceA, "pc")
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for code, v := range map[string]string{"limits_max_turns": "11", "limits_wall_minutes": "22", "claude_model": "m3"} {
		wg.Add(1)
		go func(code, v string) {
			defer wg.Done()
			_, err := e.s.SetDeviceSetting(e.ctx, workspaceA, "pc", code, wsS(v), "o")
			errs <- err
		}(code, v)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	_, st, _ := e.s.DeviceSettings(e.ctx, workspaceA, "pc")
	if st.MaxTurns == nil || *st.MaxTurns != 11 || st.WallMinutes == nil || *st.WallMinutes != 22 || st.ClaudeModel == nil || *st.ClaudeModel != "m3" {
		t.Fatalf("lost update: %+v", st)
	}
	if got := len(e.auditRows(t, d.ID)); got != 3 {
		t.Fatalf("audit rows %d", got)
	}
}

// TC-14 (REQ-2): the lease carries the settings of lease time.
func TestLeaseCarriesSettingsAtLeaseTime(t *testing.T) {
	e := newW7(t)
	d, _ := e.enroll(t, workspaceA, "pc")
	e.job(t, workspaceA, nil, "")
	e.job(t, workspaceA, nil, "")
	if _, err := e.s.SetDeviceSetting(e.ctx, workspaceA, "pc", "limits_max_turns", wsS("30"), "o"); err != nil {
		t.Fatal(err)
	}
	l1 := e.mustLease(t, d)
	if l1.Settings.MaxTurns == nil || *l1.Settings.MaxTurns != 30 {
		t.Fatalf("new lease settings %+v", l1.Settings)
	}
	e.s.SetDeviceSetting(e.ctx, workspaceA, "pc", "limits_max_turns", wsS("50"), "o")
	e.s.SetDeviceSetting(e.ctx, workspaceA, "pc", "claude_model", wsS("m2"), "o")
	// reissue: the device polls again holding a LEASED job
	e.advance(time.Second) // R-5: only a poll started after the lease reissues it
	l2, found, err := e.s.LeasePoll(e.ctx, d, e.s.PollStart())
	if err != nil || !found || l2.Job.ID != l1.Job.ID {
		t.Fatalf("reissue: %+v %v %v", l2.Job.ID, found, err)
	}
	if l2.Settings.MaxTurns == nil || *l2.Settings.MaxTurns != 50 || l2.Settings.ClaudeModel == nil || *l2.Settings.ClaudeModel != "m2" {
		t.Fatalf("reissued lease settings %+v", l2.Settings)
	}
	// finish, then unset: the next job's lease has no max_turns
	if _, _, err := e.s.ReportResult(e.ctx, d, l2.Job.ID, l2.LeaseToken, "k", okResult("succeeded")); err != nil {
		t.Fatal(err)
	}
	e.s.SetDeviceSetting(e.ctx, workspaceA, "pc", "limits_max_turns", nil, "o")
	l3 := e.mustLease(t, d)
	if l3.Settings.MaxTurns != nil || l3.Settings.ClaudeModel == nil {
		t.Fatalf("third lease settings %+v", l3.Settings)
	}
}

// TC-14b (REQ-2): another device's settings never leak into a lease.
func TestLeaseSettingsAreSeparatePerDevice(t *testing.T) {
	e := newW7(t)
	a, _ := e.enroll(t, workspaceA, "a")
	e.enroll(t, workspaceA, "b")
	e.s.SetDeviceSetting(e.ctx, workspaceA, "b", "limits_max_turns", wsS("9"), "o")
	e.job(t, workspaceA, nil, "")
	if l := e.mustLease(t, a); !l.Settings.IsZero() {
		t.Fatalf("device a got %+v", l.Settings)
	}
}

// TC-15 (REQ-2): a damaged settings row does not block leasing.
func TestLeaseSurvivesCorruptSettings(t *testing.T) {
	e := newW7(t)
	d, _ := e.enroll(t, workspaceA, "pc")
	mustExec(t, e.ctx, e.pool, `INSERT INTO worker_device_settings(device_id, workspace_id, settings, updated_by) VALUES($1,$2,'{"limits_max_turns":"many","claude_model":5,"extra":{"a":1}}','t')`, d.ID, workspaceA)
	e.job(t, workspaceA, nil, "")
	l := e.mustLease(t, d)
	if l.Job.ID == "" {
		t.Fatal("no lease")
	}
	if !l.Settings.IsZero() {
		t.Fatalf("garbage surfaced: %+v", l.Settings)
	}
	if _, _, err := e.s.DeviceSettings(e.ctx, workspaceA, "pc"); err != nil {
		t.Fatalf("read of damaged row: %v", err)
	}
	// out-of-range or badly shaped values are dropped key by key; valid ones stay
	d2, _ := e.enroll(t, workspaceA, "pc2")
	mustExec(t, e.ctx, e.pool, `INSERT INTO worker_device_settings(device_id, workspace_id, settings, updated_by) VALUES($1,$2,'{"limits_max_turns":5000,"claude_model":"-bad","limits_wall_minutes":7}','t')`, d2.ID, workspaceA)
	e.job(t, workspaceA, nil, "")
	l2 := e.mustLease(t, d2)
	if l2.Settings.MaxTurns != nil || l2.Settings.ClaudeModel != nil || l2.Settings.WallMinutes == nil || *l2.Settings.WallMinutes != 7 {
		t.Fatalf("invalid values not dropped: %+v", l2.Settings)
	}
	_, st, _ := e.s.DeviceSettings(e.ctx, workspaceA, "pc2")
	if st.MaxTurns != nil || st.ClaudeModel != nil || st.WallMinutes == nil {
		t.Fatalf("config read shows invalid values: %+v", st)
	}
}

// TC-16 (REQ-2): features are stored deduped and bounded.
func TestPollStoresBoundedFeatures(t *testing.T) {
	e := newW7(t)
	d, _ := e.enroll(t, workspaceA, "pc")
	feats := []string{"session.v1", "settings_v1", "session.v1", "", strings.Repeat("x", 65), strings.Repeat("y", 64)}
	for i := 0; i < 20; i++ {
		feats = append(feats, "f"+strings.Repeat("z", i))
	}
	if _, _, err := e.s.LeasePollFeatures(e.ctx, d, e.s.PollStart(), feats); err != nil {
		t.Fatal(err)
	}
	dev, _, err := e.s.DeviceSettings(e.ctx, workspaceA, "pc")
	if err != nil {
		t.Fatal(err)
	}
	if len(dev.Features) != 16 || dev.Features[0] != "session.v1" || dev.Features[1] != "settings_v1" || dev.Features[2] != strings.Repeat("y", 64) {
		t.Fatalf("features %v", dev.Features)
	}
	seen := map[string]bool{}
	for _, f := range dev.Features {
		if f == "" || len(f) > 64 || seen[f] {
			t.Fatalf("bad feature %q in %v", f, dev.Features)
		}
		seen[f] = true
	}
	// a later poll replaces the list
	e.s.LeasePollFeatures(e.ctx, d, e.s.PollStart(), []string{"session.v1"})
	dev, _, _ = e.s.DeviceSettings(e.ctx, workspaceA, "pc")
	if !reflect.DeepEqual(dev.Features, []string{"session.v1"}) {
		t.Fatalf("features after second poll %v", dev.Features)
	}
}

// TC-17 (REQ-2): LeaseJob and LeasePoll do not wipe stored features.
func TestLeaseJobAndLeasePollKeepFeatures(t *testing.T) {
	e := newW7(t)
	d, _ := e.enroll(t, workspaceA, "pc")
	e.s.LeasePollFeatures(e.ctx, d, e.s.PollStart(), []string{"settings_v1"})
	e.lease(t, d)
	if _, _, err := e.s.LeasePoll(e.ctx, d, e.s.PollStart()); err != nil {
		t.Fatal(err)
	}
	dev, _, _ := e.s.DeviceSettings(e.ctx, workspaceA, "pc")
	if !reflect.DeepEqual(dev.Features, []string{"settings_v1"}) {
		t.Fatalf("features wiped: %v", dev.Features)
	}
}

// TC-31 (REQ-6): one settings event per rejected code, none repeated by a
// duplicate result upload.
func TestResultSettingsRejectedEventsOnce(t *testing.T) {
	e := newW7(t)
	d, _ := e.enroll(t, workspaceA, "pc")
	j := e.job(t, workspaceA, nil, "")
	l := e.mustLease(t, d)
	res := okResult("succeeded")
	res.SettingsRejected = []string{"limits_max_turns", "claude_model"}
	if _, dup, err := e.s.ReportResult(e.ctx, d, j.ID, l.LeaseToken, "k1", res); err != nil || dup {
		t.Fatalf("first: dup=%v %v", dup, err)
	}
	if _, dup, err := e.s.ReportResult(e.ctx, d, j.ID, l.LeaseToken, "k1", res); err != nil || !dup {
		t.Fatalf("second: dup=%v %v", dup, err)
	}
	for _, code := range res.SettingsRejected {
		if n := e.countEvents(t, "settings:settings_rejected_"+code); n != 1 {
			t.Fatalf("%s: %d events: %v", code, n, e.events(t))
		}
	}
	got, _ := e.s.GetJob(e.ctx, workspaceA, j.ID)
	if got.Result == nil || !reflect.DeepEqual(got.Result.SettingsRejected, res.SettingsRejected) {
		t.Fatalf("result lost settings_rejected: %+v", got.Result)
	}
	// invalid code is refused and writes no event
	j2 := e.job(t, workspaceA, nil, "")
	l2 := e.mustLease(t, d)
	bad := okResult("succeeded")
	bad.SettingsRejected = []string{"tools"}
	if _, _, err := e.s.ReportResult(e.ctx, d, j2.ID, l2.LeaseToken, "k2", bad); !errors.Is(err, behavior.ErrInvalid) {
		t.Fatalf("unknown code accepted: %v", err)
	}
	if n := e.countEvents(t, "settings:settings_rejected_tools"); n != 0 {
		t.Fatalf("event for unknown code: %d", n)
	}
}

// TC-33b (REQ-6): telemetry local_settings round trip and validation.
func TestTelemetryLocalSettingsRoundTrip(t *testing.T) {
	e := newW7(t)
	d, _ := e.enroll(t, workspaceA, "pc")
	tel := behavior.WorkerTelemetry{State: "idle", Executor: "claude", LocalSettings: &behavior.WorkerSettings{ClaudeModel: wsS("m-local"), MaxTurns: wsI(25)}}
	if err := e.s.RecordTelemetry(e.ctx, d, tel); err != nil {
		t.Fatal(err)
	}
	recs, err := e.s.ListTelemetry(e.ctx, workspaceA)
	if err != nil || len(recs) != 1 || recs[0].Snapshot.LocalSettings == nil {
		t.Fatalf("round trip: %+v %v", recs, err)
	}
	ls := recs[0].Snapshot.LocalSettings
	if ls.ClaudeModel == nil || *ls.ClaudeModel != "m-local" || ls.MaxTurns == nil || *ls.MaxTurns != 25 {
		t.Fatalf("local settings %+v", ls)
	}
	tel.LocalSettings = &behavior.WorkerSettings{MaxTurns: wsI(1001)}
	if err := e.s.RecordTelemetry(e.ctx, d, tel); !errors.Is(err, behavior.ErrInvalid) {
		t.Fatalf("out-of-range local settings accepted: %v", err)
	}
	recs, _ = e.s.ListTelemetry(e.ctx, workspaceA)
	if recs[0].Snapshot.LocalSettings.MaxTurns == nil || *recs[0].Snapshot.LocalSettings.MaxTurns != 25 {
		t.Fatal("rejected snapshot replaced the stored one")
	}
}

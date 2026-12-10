package storage

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/LDKhangg/nexus-hub/internal/adapters/storage/sqlc"
	"github.com/LDKhangg/nexus-hub/internal/behavior"
)

const (
	maxStoredFeatures   = 16
	maxStoredFeatureLen = 64
)

// boundedFeaturesJSON dedups the advertised features, drops entries longer
// than 64 bytes and keeps at most 16.
func boundedFeaturesJSON(features []string) []byte {
	out := make([]string, 0, len(features))
	seen := map[string]bool{}
	for _, f := range features {
		if f == "" || len(f) > maxStoredFeatureLen || seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, f)
		if len(out) == maxStoredFeatures {
			break
		}
	}
	b, _ := json.Marshal(out)
	return b
}

// deviceSettings reads the device's settings; no row is the zero value.
func deviceSettings(ctx context.Context, q *sqlc.Queries, dev pgtype.UUID) (behavior.WorkerSettings, error) {
	raw, err := q.GetWorkerDeviceSettings(ctx, dev)
	if err != nil {
		if isNoRows(err) {
			return behavior.WorkerSettings{}, nil
		}
		return behavior.WorkerSettings{}, err
	}
	return decodeSettings(raw), nil
}

func decodeSettings(raw []byte) behavior.WorkerSettings {
	var st behavior.WorkerSettings
	if err := json.Unmarshal(raw, &st); err != nil {
		return behavior.WorkerSettings{}
	}
	// A value that fails the hub's own check never reaches a lease.
	for _, code := range st.Invalid() {
		st.Unset(code)
	}
	return st
}

// DeviceSettings resolves the active device by name and returns its settings.
func (s *WorkerStore) DeviceSettings(ctx context.Context, workspaceID, deviceName string) (behavior.WorkerDevice, behavior.WorkerSettings, error) {
	ws, err := parseDBID(workspaceID)
	if err != nil {
		return behavior.WorkerDevice{}, behavior.WorkerSettings{}, invalid("workspace_id")
	}
	dev, err := s.q.GetActiveWorkerDeviceByNameRead(ctx, sqlc.GetActiveWorkerDeviceByNameReadParams{
		WorkspaceID: ws, Name: strings.TrimSpace(deviceName),
	})
	if err != nil {
		if isNoRows(err) {
			return behavior.WorkerDevice{}, behavior.WorkerSettings{}, behavior.ErrWorkerDeviceNotFound
		}
		return behavior.WorkerDevice{}, behavior.WorkerSettings{}, err
	}
	st, err := deviceSettings(ctx, s.q, dev.ID)
	if err != nil {
		return behavior.WorkerDevice{}, behavior.WorkerSettings{}, err
	}
	return mapWorkerDevice(dev), st, nil
}

// SetDeviceSetting sets or unsets one key in one transaction. The merged
// result is checked, and an audit row is written only when the value changed.
func (s *WorkerStore) SetDeviceSetting(ctx context.Context, workspaceID, deviceName, code string, value *string, actor string) (*string, error) {
	ws, err := parseDBID(workspaceID)
	if err != nil {
		return nil, invalid("workspace_id")
	}
	if _, ok := behavior.WorkerSettingDotted(code); !ok {
		var probe behavior.WorkerSettings
		return nil, probe.CheckKey(code)
	}
	if len(actor) > 128 {
		actor = actor[:128]
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer s.rollback(tx)
	q := s.q.WithTx(tx)
	dev, err := q.GetActiveWorkerDeviceByName(ctx, sqlc.GetActiveWorkerDeviceByNameParams{
		WorkspaceID: ws, Name: strings.TrimSpace(deviceName),
	})
	if err != nil {
		if isNoRows(err) {
			return nil, behavior.ErrWorkerDeviceNotFound
		}
		return nil, err
	}
	var st behavior.WorkerSettings
	raw, err := q.LockWorkerDeviceSettings(ctx, dev.ID)
	if err != nil && !isNoRows(err) {
		return nil, err
	}
	if err == nil {
		st = decodeSettings(raw)
	}
	var old *string
	if v, ok := st.Get(code); ok {
		old = &v
	}
	if value != nil {
		if err := st.Set(code, *value); err != nil {
			return nil, err
		}
	} else {
		st.Unset(code)
	}
	if err := st.CheckKey(code); err != nil {
		return nil, err
	}
	var cur *string
	if v, ok := st.Get(code); ok {
		cur = &v
	}
	if (old == nil) == (cur == nil) && (old == nil || *old == *cur) {
		return old, nil // no change: no write, no audit
	}
	merged, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	if err := q.UpsertWorkerDeviceSettings(ctx, sqlc.UpsertWorkerDeviceSettingsParams{
		DeviceID: dev.ID, WorkspaceID: ws, Settings: merged, UpdatedBy: actor,
	}); err != nil {
		return nil, err
	}
	if err := q.InsertWorkerSettingsAudit(ctx, sqlc.InsertWorkerSettingsAuditParams{
		WorkspaceID: ws, DeviceID: dev.ID, KeyCode: code, OldValue: textPtr(old), NewValue: textPtr(cur), Actor: actor,
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return old, nil
}

func textPtr(v *string) pgtype.Text {
	if v == nil {
		return pgtype.Text{}
	}
	return pgtype.Text{String: *v, Valid: true}
}

var _ behavior.WorkerSettingsStore = (*WorkerStore)(nil)

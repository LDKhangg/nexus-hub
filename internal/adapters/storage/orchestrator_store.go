package storage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/adapters/storage/sqlc"
	"github.com/LDKhangg/nexus-hub/internal/orchestrator"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var _ orchestrator.PlanStore = (*OrchestratorStore)(nil)

// OrchestratorStore keeps sanitized orchestrator plans, tasks and decisions.
type OrchestratorStore struct {
	pool *pgxpool.Pool
	q    *sqlc.Queries
}

func NewOrchestratorStore(pool *pgxpool.Pool) (*OrchestratorStore, error) {
	if pool == nil {
		return nil, errors.New("orchestrator store requires pool")
	}
	return &OrchestratorStore{pool: pool, q: sqlc.New(pool)}, nil
}

func (s *OrchestratorStore) rollback(tx pgx.Tx) {
	c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = tx.Rollback(c)
}

func jsonOrDefault(raw json.RawMessage, def string) []byte {
	if len(raw) == 0 {
		return []byte(def)
	}
	return raw
}

func refsJSON(refs []string) []byte {
	if refs == nil {
		refs = []string{}
	}
	b, _ := json.Marshal(refs)
	return b
}

func refsFromJSON(raw []byte) []string {
	var refs []string
	_ = json.Unmarshal(raw, &refs)
	if refs == nil {
		refs = []string{}
	}
	return refs
}

func nonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func mapOrchestratorPlan(r sqlc.OrchestratorPlan) orchestrator.PlanRecord {
	return orchestrator.PlanRecord{
		ID: r.ID, ExecutionID: r.ExecutionID, Version: int(r.Version), SchemaVersion: int(r.SchemaVersion),
		Intent: r.Intent, TaskType: r.TaskType, Priority: r.Priority, Complexity: r.Complexity,
		Confidence: r.Confidence, Budget: json.RawMessage(r.Budget), Status: r.Status,
		TokensIn: r.TokensIn, TokensOut: r.TokensOut, CostUSD: r.CostUsd, CreatedAt: r.CreatedAt.Time,
	}
}

func mapOrchestratorTask(r sqlc.OrchestratorPlanTask) orchestrator.PlanTaskRecord {
	result, acceptanceHint := taskResultFromStorage(r.Result)
	return orchestrator.PlanTaskRecord{
		PlanID: r.PlanID, Key: r.Key, Title: r.Title, Capabilities: nonNil(r.Capabilities), DependsOn: nonNil(r.DependsOn),
		Priority: r.Priority, Complexity: r.Complexity, AcceptanceHint: acceptanceHint, Executor: r.Executor, State: r.State,
		ResultStepID: r.ResultStepID, Result: result, EvidenceRefs: refsFromJSON(r.EvidenceRefs),
		Merge: mergeFromJSON(r.MergeTarget), UpdatedAt: r.UpdatedAt.Time,
	}
}

// mergeFromJSON decodes a stored merge target; a value that does not
// decode or validate is dropped (the merge task then fails closed).
func mergeFromJSON(b []byte) *orchestrator.MergeTarget {
	if len(b) == 0 {
		return nil
	}
	var m orchestrator.MergeTarget
	if json.Unmarshal(b, &m) != nil || !orchestrator.ValidMergeTarget(&m) {
		return nil
	}
	return &m
}

// mergeJSON encodes a merge target for storage; nil stores SQL NULL.
func mergeJSON(m *orchestrator.MergeTarget) ([]byte, error) {
	if m == nil {
		return nil, nil
	}
	if !orchestrator.ValidMergeTarget(m) {
		return nil, invalid("merge_target")
	}
	return json.Marshal(m)
}

func mapOrchestratorDecision(r sqlc.OrchestratorDecision) orchestrator.DecisionRecord {
	return orchestrator.DecisionRecord{
		ID: r.ID, ExecutionID: r.ExecutionID, PlanVersion: int(r.PlanVersion), TaskKey: r.TaskKey.String,
		Decision: r.Decision, ReasonCode: r.ReasonCode, ConvertedFrom: r.ConvertedFrom.String,
		EvidenceRefs: refsFromJSON(r.EvidenceRefs), CreatedAt: r.CreatedAt.Time,
	}
}

// InsertPlan stores the plan and all its tasks in one transaction. Task
// state, result step, result and evidence are stored too, so tasks carried
// into a new plan version keep them; an empty state is PENDING.
func (s *OrchestratorStore) InsertPlan(ctx context.Context, workspaceID string, plan orchestrator.PlanRecord, tasks []orchestrator.PlanTaskRecord) (orchestrator.PlanRecord, error) {
	ws, err := parseDBID(workspaceID)
	if err != nil {
		return orchestrator.PlanRecord{}, invalid("workspace_id")
	}
	if plan.ExecutionID <= 0 || plan.Version < 1 || len(tasks) == 0 || len(tasks) > orchestrator.MaxPlanTasks {
		return orchestrator.PlanRecord{}, invalid("plan")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return orchestrator.PlanRecord{}, err
	}
	defer s.rollback(tx)
	q := s.q.WithTx(tx)
	row, err := q.InsertOrchestratorPlan(ctx, sqlc.InsertOrchestratorPlanParams{
		WorkspaceID: ws, ExecutionID: plan.ExecutionID, Version: int32(plan.Version), SchemaVersion: int32(max(plan.SchemaVersion, 1)),
		Intent: plan.Intent, TaskType: plan.TaskType, Priority: defaultStr(plan.Priority, "normal"),
		Complexity: defaultStr(plan.Complexity, "m"), Confidence: plan.Confidence, Budget: jsonOrDefault(plan.Budget, "{}"),
		TokensIn: plan.TokensIn, TokensOut: plan.TokensOut, CostUsd: plan.CostUSD,
	})
	if err != nil {
		return orchestrator.PlanRecord{}, topicError(err)
	}
	for _, t := range tasks {
		merge, err := mergeJSON(t.Merge)
		if err != nil {
			return orchestrator.PlanRecord{}, err
		}
		if _, err := q.InsertOrchestratorPlanTask(ctx, sqlc.InsertOrchestratorPlanTaskParams{
			WorkspaceID: ws, PlanID: row.ID, Key: t.Key, Title: t.Title,
			Capabilities: nonNil(t.Capabilities), DependsOn: nonNil(t.DependsOn),
			Priority: defaultStr(t.Priority, "normal"), Complexity: defaultStr(t.Complexity, "m"), Executor: t.Executor,
			State: defaultStr(t.State, "PENDING"), ResultStepID: t.ResultStepID, Result: storedTaskResult(t), EvidenceRefs: refsJSON(t.EvidenceRefs),
			MergeTarget: merge,
		}); err != nil {
			return orchestrator.PlanRecord{}, topicError(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return orchestrator.PlanRecord{}, err
	}
	return mapOrchestratorPlan(row), nil
}

// rawOrNil stores an empty result as SQL NULL.
func rawOrNil(r json.RawMessage) []byte {
	if len(r) == 0 {
		return nil
	}
	return []byte(r)
}

func storedTaskResult(t orchestrator.PlanTaskRecord) []byte {
	if len(t.Result) > 0 {
		return rawOrNil(t.Result)
	}
	hint := strings.TrimSpace(t.AcceptanceHint)
	if hint == "" {
		return nil
	}
	b, _ := json.Marshal(map[string]string{"acceptance_hint": hint})
	return b
}

func taskResultFromStorage(raw []byte) (json.RawMessage, string) {
	var metadata map[string]json.RawMessage
	if json.Unmarshal(raw, &metadata) == nil && len(metadata) == 1 {
		if value, ok := metadata["acceptance_hint"]; ok {
			var hint string
			if json.Unmarshal(value, &hint) == nil {
				return nil, hint
			}
		}
	}
	return json.RawMessage(raw), ""
}

func defaultStr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// SetPlanStatus changes only the status of a plan version.
func (s *OrchestratorStore) SetPlanStatus(ctx context.Context, workspaceID string, executionID int64, version int, status string) error {
	ws, err := parseDBID(workspaceID)
	if err != nil {
		return invalid("workspace_id")
	}
	_, err = s.q.SetOrchestratorPlanStatus(ctx, sqlc.SetOrchestratorPlanStatusParams{
		WorkspaceID: ws, ExecutionID: executionID, Version: int32(version), Status: status,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return invalid("plan")
	}
	return topicError(err)
}

// UpdateTask sets a task's state, executor, result and evidence.
func (s *OrchestratorStore) UpdateTask(ctx context.Context, workspaceID string, t orchestrator.PlanTaskRecord) error {
	ws, err := parseDBID(workspaceID)
	if err != nil {
		return invalid("workspace_id")
	}
	_, err = s.q.UpdateOrchestratorPlanTask(ctx, sqlc.UpdateOrchestratorPlanTaskParams{
		WorkspaceID: ws, PlanID: t.PlanID, Key: t.Key, State: t.State, Executor: t.Executor,
		ResultStepID: t.ResultStepID, Result: storedTaskResult(t), EvidenceRefs: refsJSON(t.EvidenceRefs),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return invalid("task")
	}
	return topicError(err)
}

// InsertDecision records one decision (including a Go conversion).
func (s *OrchestratorStore) InsertDecision(ctx context.Context, workspaceID string, d orchestrator.DecisionRecord) (orchestrator.DecisionRecord, error) {
	ws, err := parseDBID(workspaceID)
	if err != nil {
		return orchestrator.DecisionRecord{}, invalid("workspace_id")
	}
	row, err := s.q.InsertOrchestratorDecision(ctx, sqlc.InsertOrchestratorDecisionParams{
		WorkspaceID: ws, ExecutionID: d.ExecutionID, PlanVersion: int32(d.PlanVersion), TaskKey: optText(d.TaskKey),
		Decision: d.Decision, ReasonCode: d.ReasonCode, ConvertedFrom: optText(d.ConvertedFrom), EvidenceRefs: refsJSON(d.EvidenceRefs),
	})
	if err != nil {
		return orchestrator.DecisionRecord{}, topicError(err)
	}
	return mapOrchestratorDecision(row), nil
}

func (s *OrchestratorStore) ListPlans(ctx context.Context, workspaceID string, executionID int64) ([]orchestrator.PlanRecord, error) {
	ws, err := parseDBID(workspaceID)
	if err != nil {
		return nil, invalid("workspace_id")
	}
	rows, err := s.q.ListOrchestratorPlans(ctx, sqlc.ListOrchestratorPlansParams{WorkspaceID: ws, ExecutionID: executionID})
	if err != nil {
		return nil, err
	}
	out := make([]orchestrator.PlanRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, mapOrchestratorPlan(r))
	}
	return out, nil
}

// ListTasks returns the tasks of every plan version of an execution, by version.
func (s *OrchestratorStore) ListTasks(ctx context.Context, workspaceID string, executionID int64) ([]orchestrator.PlanTaskRecord, error) {
	ws, err := parseDBID(workspaceID)
	if err != nil {
		return nil, invalid("workspace_id")
	}
	rows, err := s.q.ListOrchestratorPlanTasks(ctx, sqlc.ListOrchestratorPlanTasksParams{WorkspaceID: ws, ExecutionID: executionID})
	if err != nil {
		return nil, err
	}
	out := make([]orchestrator.PlanTaskRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, mapOrchestratorTask(r))
	}
	return out, nil
}

func (s *OrchestratorStore) ListDecisions(ctx context.Context, workspaceID string, executionID int64) ([]orchestrator.DecisionRecord, error) {
	ws, err := parseDBID(workspaceID)
	if err != nil {
		return nil, invalid("workspace_id")
	}
	rows, err := s.q.ListOrchestratorDecisions(ctx, sqlc.ListOrchestratorDecisionsParams{WorkspaceID: ws, ExecutionID: executionID})
	if err != nil {
		return nil, err
	}
	out := make([]orchestrator.DecisionRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, mapOrchestratorDecision(r))
	}
	return out, nil
}

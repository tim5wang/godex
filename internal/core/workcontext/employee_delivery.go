package workcontext

import (
	"context"
	"encoding/json"
	"maps"
)

func init() {
	migrations[22] = []string{
		`ALTER TABLE wc_employees ADD COLUMN delivery_learning TEXT NOT NULL DEFAULT '{}'`,
		`ALTER TABLE wc_employee_runs ADD COLUMN delivery_spec TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE wc_employee_runs ADD COLUMN delivery_pending INTEGER NOT NULL DEFAULT 0`,
		`CREATE INDEX wc_employee_delivery_pending ON wc_employee_runs(tenant_id,context_id,id) WHERE delivery_pending`,
	}
}

type EmployeeLearning struct {
	Preference      string `json:"preference,omitempty"`
	PreferenceRunID string `json:"preference_run_id,omitempty"`
	Procedure       string `json:"procedure,omitempty"`
	ProcedureRunID  string `json:"procedure_run_id,omitempty"`
}

// EmployeeDelivery freezes the supplied input and reviewed learning at admission.
type EmployeeDelivery struct {
	Input    string            `json:"input"`
	Learning EmployeeLearning  `json:"learning"`
	Replies  map[string]string `json:"replies,omitempty"`
}

type PendingEmployeeDelivery struct {
	Scope
	ContextID string
	RunID     string
}

func (s *Store) PendingEmployeeDeliveries(ctx context.Context) ([]PendingEmployeeDelivery, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT c.tenant_id,c.owner_id,c.id,r.id FROM wc_employee_runs r
		JOIN wc_contexts c ON c.tenant_id=r.tenant_id AND c.id=r.context_id
		WHERE r.delivery_pending AND r.card_id<>'' AND c.status='active'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []PendingEmployeeDelivery
	for rows.Next() {
		var item PendingEmployeeDelivery
		if err := rows.Scan(&item.TenantID, &item.OwnerID, &item.ContextID, &item.RunID); err != nil {
			return nil, err
		}
		pending = append(pending, item)
	}
	return pending, rows.Err()
}

func (s *Store) EmployeeRun(ctx context.Context, employee Employee, runID string) (EmployeeRun, error) {
	run, err := scanEmployeeRun(s.db.QueryRowContext(ctx, `SELECT `+employeeRunColumns+` FROM wc_employee_runs
		WHERE tenant_id=? AND context_id=? AND id=?`, employee.TenantID, employee.ContextID, runID))
	return run, notFound(err)
}

func (s *Store) SetEmployeeDeliveryPending(ctx context.Context, employee Employee, runID string, pending bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE wc_employee_runs SET delivery_pending=?
		WHERE tenant_id=? AND context_id=? AND id=?`, pending, employee.TenantID, employee.ContextID, runID)
	return err
}

func (s *Store) ReplyToEmployeeDelivery(ctx context.Context, employee Employee, run EmployeeRun, turnID, answer string) error {
	previous, err := json.Marshal(run.Delivery)
	if err != nil {
		return err
	}
	delivery := *run.Delivery
	delivery.Replies = maps.Clone(delivery.Replies)
	if delivery.Replies == nil {
		delivery.Replies = make(map[string]string)
	}
	delivery.Replies[turnID] = answer
	updatedSpec, err := json.Marshal(delivery)
	if err != nil {
		return err
	}
	// A reply and its wakeup commit together. Compare the frozen record so
	// concurrent submissions cannot overwrite an answer.
	updated, err := s.db.ExecContext(ctx, `
		UPDATE wc_employee_runs SET delivery_spec=?, delivery_pending=1
		WHERE tenant_id=? AND context_id=? AND id=? AND delivery_spec=?
		AND EXISTS (SELECT 1 FROM wc_contexts WHERE tenant_id=? AND id=? AND owner_id=? AND status<>'archived')`,
		string(updatedSpec), employee.TenantID, employee.ContextID, run.ID, string(previous),
		employee.TenantID, employee.ContextID, employee.OwnerID)
	if err != nil {
		return err
	}
	n, err := updated.RowsAffected()
	if err == nil && n != 1 {
		return ErrConflict
	}
	return err
}

func (s *Store) SaveEmployeeLearning(ctx context.Context, employee Employee, learning EmployeeLearning) error {
	raw, err := json.Marshal(learning)
	if err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `UPDATE wc_employees SET delivery_learning=?
		WHERE tenant_id=? AND context_id=?
		AND EXISTS (SELECT 1 FROM wc_contexts WHERE tenant_id=? AND id=? AND owner_id=? AND status<>'archived')`,
		string(raw), employee.TenantID, employee.ContextID, employee.TenantID, employee.ContextID, employee.OwnerID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrConflict
	}
	return err
}

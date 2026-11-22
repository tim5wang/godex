package workcontext

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

func init() {
	migrations[16] = []string{
		`CREATE TABLE wc_employees (
			tenant_id TEXT NOT NULL, context_id TEXT NOT NULL, id TEXT NOT NULL,
			spec TEXT NOT NULL, enabled INTEGER NOT NULL, next_run_at TEXT NOT NULL,
			PRIMARY KEY(tenant_id, context_id),
			FOREIGN KEY(tenant_id,context_id) REFERENCES wc_contexts(tenant_id,id) ON DELETE CASCADE
		)`,
		`CREATE TABLE wc_employee_runs (
			tenant_id TEXT NOT NULL, context_id TEXT NOT NULL, id TEXT NOT NULL,
			trigger TEXT NOT NULL, card_id TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL,
			PRIMARY KEY(tenant_id,context_id,id), UNIQUE(tenant_id,context_id,trigger),
			FOREIGN KEY(tenant_id,context_id) REFERENCES wc_employees(tenant_id,context_id) ON DELETE CASCADE
		)`,
	}
}

type EmployeeSpec struct {
	Name             string   `json:"name"`
	TemplateID       string   `json:"template_id"`
	TemplateRevision string   `json:"template_revision"`
	Tools            []string `json:"tools,omitempty"`
	ProjectID        string   `json:"project_id"`
	Task             string   `json:"task"`
	Acceptance       []string `json:"acceptance"`
	RunBudget        int      `json:"run_budget"`
	EverySeconds     int      `json:"every_seconds,omitempty"`
}

type Employee struct {
	EmployeeSpec
	Scope     `json:"-"`
	ContextID string `json:"context_id"`
	ID        string `json:"id"`
	Enabled   bool   `json:"enabled"`
	NextRunAt string `json:"next_run_at,omitempty"`
}

type EmployeeRun struct {
	ID        string `json:"id"`
	Trigger   string `json:"trigger"`
	CardID    string `json:"card_id,omitempty"`
	CreatedAt string `json:"created_at"`
}

func (s *Store) CreateEmployee(ctx context.Context, scope Scope, contextID string, spec EmployeeSpec, now time.Time) (Employee, error) {
	tenant, owner := scopeArgs(scope)
	raw, err := json.Marshal(spec)
	if err != nil {
		return Employee{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Employee{}, err
	}
	defer tx.Rollback()
	if _, err := requireEditableContextTx(ctx, tx, tenant, owner, contextID); err != nil {
		return Employee{}, err
	}
	item := Employee{EmployeeSpec: spec, Scope: scope, ContextID: contextID, ID: newID(), Enabled: true, NextRunAt: nextEmployeeRun(spec, now)}
	res, err := tx.ExecContext(ctx, `INSERT INTO wc_employees VALUES (?,?,?,?,?,?)
		ON CONFLICT(tenant_id, context_id) DO NOTHING`, tenant, contextID, item.ID, string(raw), item.Enabled, item.NextRunAt)
	if err != nil {
		return Employee{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return Employee{}, errors.Join(ErrConflict, err)
	}
	return item, tx.Commit()
}

func nextEmployeeRun(spec EmployeeSpec, now time.Time) string {
	if spec.EverySeconds == 0 {
		return ""
	}
	return formatStamp(now.Add(time.Duration(spec.EverySeconds) * time.Second))
}

func (s *Store) Employee(ctx context.Context, scope Scope, contextID string) (Employee, error) {
	return readEmployee(ctx, s.db, scope, contextID)
}

func readEmployee(ctx context.Context, db rowQueryer, scope Scope, contextID string) (Employee, error) {
	tenant, owner := scopeArgs(scope)
	item := Employee{Scope: scope, ContextID: contextID}
	var raw string
	err := db.QueryRowContext(ctx, `SELECT e.id,e.spec,e.enabled,e.next_run_at FROM wc_employees e
		JOIN wc_contexts c ON c.tenant_id=e.tenant_id AND c.id=e.context_id WHERE c.tenant_id=? AND c.owner_id=? AND c.id=?`,
		tenant, owner, contextID).Scan(&item.ID, &raw, &item.Enabled, &item.NextRunAt)
	if err != nil {
		return Employee{}, notFound(err)
	}
	err = json.Unmarshal([]byte(raw), &item.EmployeeSpec)
	return item, err
}

func (s *Store) SetEmployeeEnabled(ctx context.Context, scope Scope, contextID string, enabled bool, now time.Time) (Employee, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Employee{}, err
	}
	defer tx.Rollback()
	item, err := readEmployee(ctx, tx, scope, contextID)
	if err != nil {
		return Employee{}, err
	}
	if item.Enabled != enabled {
		item.Enabled = enabled
		item.NextRunAt = ""
		if enabled {
			if _, err := requireEditableContextTx(ctx, tx, item.TenantID, item.OwnerID, contextID); err != nil {
				return Employee{}, err
			}
			item.NextRunAt = nextEmployeeRun(item.EmployeeSpec, now)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE wc_employees SET enabled=?,next_run_at=? WHERE tenant_id=? AND context_id=?`,
			item.Enabled, item.NextRunAt, item.TenantID, contextID); err != nil {
			return Employee{}, err
		}
	}
	return item, tx.Commit()
}

// ReserveEmployeeRun charges one run per stable trigger, and advances a due
// schedule in the same transaction. Replays can read the original reservation.
func (s *Store) ReserveEmployeeRun(ctx context.Context, scope Scope, contextID, trigger, due string, now time.Time) (Employee, EmployeeRun, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Employee{}, EmployeeRun{}, err
	}
	defer tx.Rollback()
	item, err := readEmployee(ctx, tx, scope, contextID)
	if err != nil {
		return item, EmployeeRun{}, err
	}
	run := EmployeeRun{Trigger: trigger}
	err = tx.QueryRowContext(ctx, `SELECT id,card_id,created_at FROM wc_employee_runs WHERE tenant_id=? AND context_id=? AND trigger=?`,
		item.TenantID, contextID, trigger).Scan(&run.ID, &run.CardID, &run.CreatedAt)
	if err == nil {
		return item, run, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return item, run, err
	}
	if !item.Enabled {
		return item, run, fmt.Errorf("%w: employee is disabled", ErrConflict)
	}
	if _, err := requireEditableContextTx(ctx, tx, item.TenantID, item.OwnerID, contextID); err != nil {
		return item, run, err
	}
	if due != "" && (due != item.NextRunAt || due > formatStamp(now)) {
		return item, run, fmt.Errorf("%w: schedule is no longer due", ErrConflict)
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM wc_employee_runs WHERE tenant_id=? AND context_id=?`,
		item.TenantID, contextID).Scan(&count); err != nil {
		return item, run, err
	}
	if count >= item.RunBudget {
		return item, run, fmt.Errorf("%w: employee run budget exhausted", ErrConflict)
	}
	run.ID, run.CreatedAt = newID(), formatStamp(now)
	if _, err := tx.ExecContext(ctx, `INSERT INTO wc_employee_runs(tenant_id,context_id,id,trigger,created_at) VALUES (?,?,?,?,?)`,
		item.TenantID, contextID, run.ID, trigger, run.CreatedAt); err != nil {
		return item, run, err
	}
	if due != "" {
		item.NextRunAt = nextEmployeeRun(item.EmployeeSpec, now)
		if _, err := tx.ExecContext(ctx, `UPDATE wc_employees SET next_run_at=? WHERE tenant_id=? AND context_id=?`,
			item.NextRunAt, item.TenantID, contextID); err != nil {
			return item, run, err
		}
	}
	return item, run, tx.Commit()
}

func (s *Store) LinkEmployeeRun(ctx context.Context, item Employee, runID, cardID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE wc_employee_runs SET card_id=? WHERE tenant_id=? AND context_id=? AND id=? AND card_id=''`,
		cardID, item.TenantID, item.ContextID, runID)
	return err
}

func (s *Store) EmployeeRuns(ctx context.Context, item Employee) ([]EmployeeRun, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,trigger,card_id,created_at FROM wc_employee_runs WHERE tenant_id=? AND context_id=? ORDER BY rowid DESC`,
		item.TenantID, item.ContextID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]EmployeeRun, 0)
	for rows.Next() {
		var run EmployeeRun
		if err := rows.Scan(&run.ID, &run.Trigger, &run.CardID, &run.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

type EmployeeTick struct {
	Scope
	ContextID string
	Trigger   string
	Due       string
}

func (s *Store) DueEmployees(ctx context.Context, now time.Time) ([]EmployeeTick, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT c.tenant_id,c.owner_id,c.id,r.trigger,'' FROM wc_employee_runs r
		JOIN wc_employees e ON e.tenant_id=r.tenant_id AND e.context_id=r.context_id
		JOIN wc_contexts c ON c.tenant_id=e.tenant_id AND c.id=e.context_id
		WHERE r.card_id='' AND e.enabled AND c.status='active'
		UNION ALL
		SELECT c.tenant_id,c.owner_id,c.id,'schedule:'||e.next_run_at,e.next_run_at FROM wc_employees e
		JOIN wc_contexts c ON c.tenant_id=e.tenant_id AND c.id=e.context_id
		WHERE e.enabled AND c.status='active' AND e.next_run_at<>'' AND e.next_run_at<=?
		AND (SELECT COUNT(*) FROM wc_employee_runs r WHERE r.tenant_id=e.tenant_id AND r.context_id=e.context_id)<json_extract(e.spec,'$.run_budget')
		ORDER BY 5, 1, 3, 4 LIMIT 16`, formatStamp(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EmployeeTick
	for rows.Next() {
		var tick EmployeeTick
		if err := rows.Scan(&tick.TenantID, &tick.OwnerID, &tick.ContextID, &tick.Trigger, &tick.Due); err != nil {
			return nil, err
		}
		out = append(out, tick)
	}
	return out, rows.Err()
}

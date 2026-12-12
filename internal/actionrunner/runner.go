// Package actionrunner executes explicit, provider-neutral actions with durable replay protection.
package actionrunner

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Request is one explicit action. DependsOn names action IDs in the same batch.
type Request struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Target    string          `json:"target"`
	Input     json.RawMessage `json:"input"`
	DependsOn []string        `json:"depends_on,omitempty"`
}

// Outcome is an action result. The waiting status is transient and is not stored.
type Outcome struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// Handler validates request shape, checks authorization, then performs the action.
type Handler interface {
	Validate(context.Context, Request) error
	Authorize(context.Context, Request) error
	Execute(context.Context, Request) error
}

// Registry makes each registered action available without a separate enable switch.
type Registry map[string]Handler

// Runner persists action identity and outcome in SQLite.
type Runner struct {
	db       *sql.DB
	registry Registry
	now      func() time.Time
}

// Open creates or opens a durable action journal.
func Open(ctx context.Context, path string, registry Registry) (*Runner, error) {
	if strings.TrimSpace(path) == "" || registry == nil {
		return nil, errors.New("path and registry are required")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open action journal: %w", err)
	}
	db.SetMaxOpenConns(1)
	statements := []string{
		`PRAGMA busy_timeout=5000`,
		`PRAGMA journal_mode=WAL`,
		issueAttemptsSchema,
		issueAttemptsIndex,
		`CREATE TABLE IF NOT EXISTS action_runs (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			request_hash TEXT NOT NULL,
			status TEXT NOT NULL CHECK(status IN ('running','succeeded','rejected','skipped','uncertain')),
			reason TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS action_audit (
			id INTEGER PRIMARY KEY,
			request_index INTEGER NOT NULL,
			action_id TEXT NOT NULL,
			name TEXT NOT NULL,
			status TEXT NOT NULL,
			reason TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
	}
	for _, statement := range statements {
		if err := execWithBusyRetry(ctx, db, statement); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("initialize action journal: %w", err)
		}
	}
	return &Runner{db: db, registry: registry, now: time.Now}, nil
}

func execWithBusyRetry(ctx context.Context, db *sql.DB, statement string) error {
	backoff := 10 * time.Millisecond
	for attempt := 0; ; attempt++ {
		_, err := db.ExecContext(ctx, statement)
		if err == nil || !isSQLiteBusy(err) || attempt == 9 {
			return err
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		backoff *= 2
	}
}

func isSQLiteBusy(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "database is locked") || strings.Contains(message, "sqlite_busy")
}

// Close closes the journal.
func (r *Runner) Close() error { return r.db.Close() }

// Run validates the full dependency graph, then executes independent actions.
func (r *Runner) Run(ctx context.Context, requests []Request) []Outcome {
	outcomes := make([]Outcome, len(requests))
	positions := make(map[string][]int, len(requests))
	hashes := make([]string, len(requests))
	valid := make([]bool, len(requests))

	for i, request := range requests {
		outcomes[i] = Outcome{ID: request.ID, Name: request.Name}
		positions[request.ID] = append(positions[request.ID], i)
		hash, err := requestHash(request)
		if strings.TrimSpace(request.ID) == "" || strings.TrimSpace(request.Name) == "" || err != nil {
			reason := "action ID and name are required"
			if err != nil {
				reason = "request is not valid JSON"
			}
			outcomes[i] = Outcome{ID: request.ID, Name: request.Name, Status: "rejected", Reason: reason}
			if !r.audit(ctx, i, request, outcomes[i]) {
				outcomes[i].Status, outcomes[i].Reason = "uncertain", "action outcome could not be audited"
			}
			continue
		}
		hashes[i], valid[i] = hash, true
	}

	for id, indices := range positions {
		if id == "" || len(indices) < 2 {
			continue
		}
		for _, i := range indices {
			valid[i] = false
			outcomes[i] = Outcome{ID: requests[i].ID, Name: requests[i].Name, Status: "rejected", Reason: "duplicate action ID"}
			if !r.audit(ctx, i, requests[i], outcomes[i]) {
				outcomes[i].Status, outcomes[i].Reason = "uncertain", "action outcome could not be audited"
			}
		}
	}

	cycles := findCycles(requests, positions, valid)
	for i, request := range requests {
		if !valid[i] {
			continue
		}
		if cycles[i] {
			outcomes[i] = r.record(ctx, request, hashes[i], Outcome{ID: request.ID, Name: request.Name, Status: "skipped", Reason: "dependency cycle"})
			valid[i] = false
			continue
		}
		for _, dependency := range request.DependsOn {
			indices := positions[dependency]
			if len(indices) != 1 || !valid[indices[0]] {
				outcomes[i] = r.record(ctx, request, hashes[i], Outcome{ID: request.ID, Name: request.Name, Status: "skipped", Reason: "invalid dependency graph"})
				valid[i] = false
				break
			}
		}
	}

	visited := make([]bool, len(requests))
	var execute func(int)
	execute = func(i int) {
		if visited[i] || !valid[i] {
			return
		}
		visited[i] = true
		request := requests[i]
		for _, dependency := range request.DependsOn {
			dependencyIndex := positions[dependency][0]
			execute(dependencyIndex)
			if outcomes[dependencyIndex].Status != "succeeded" {
				if outcomes[dependencyIndex].Status == "running" || outcomes[dependencyIndex].Status == "waiting" {
					if existing := r.existing(ctx, request, hashes[i]); existing != nil {
						outcomes[i] = *existing
					} else {
						outcomes[i] = Outcome{ID: request.ID, Name: request.Name, Status: "waiting", Reason: "dependency " + dependency + " is not complete"}
					}
					return
				}
				outcomes[i] = r.record(ctx, request, hashes[i], Outcome{
					ID: request.ID, Name: request.Name, Status: "skipped",
					Reason: "dependency " + dependency + " did not succeed",
				})
				return
			}
		}
		outcomes[i] = r.runOne(ctx, request, hashes[i])
	}
	for i := range requests {
		execute(i)
	}
	return outcomes
}

func requestHash(request Request) (string, error) {
	encoded, err := json.Marshal(request)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

func findCycles(requests []Request, positions map[string][]int, valid []bool) []bool {
	cycles := make([]bool, len(requests))
	state := make([]uint8, len(requests))
	stack := make([]int, 0, len(requests))
	var visit func(int)
	visit = func(i int) {
		if !valid[i] || state[i] == 2 {
			return
		}
		if state[i] == 1 {
			for n := len(stack) - 1; n >= 0; n-- {
				cycles[stack[n]] = true
				if stack[n] == i {
					break
				}
			}
			return
		}
		state[i] = 1
		stack = append(stack, i)
		for _, dependency := range requests[i].DependsOn {
			indices := positions[dependency]
			if len(indices) == 1 && valid[indices[0]] {
				visit(indices[0])
			}
		}
		stack = stack[:len(stack)-1]
		state[i] = 2
	}
	for i := range requests {
		visit(i)
	}
	return cycles
}

func (r *Runner) runOne(ctx context.Context, request Request, hash string) Outcome {
	claimed, existing := r.claim(ctx, request, hash)
	if existing != nil {
		return *existing
	}
	if !claimed {
		return Outcome{ID: request.ID, Name: request.Name, Status: "uncertain", Reason: "action claim could not be journaled"}
	}

	result := Outcome{ID: request.ID, Name: request.Name, Status: "rejected"}
	handler, ok := r.registry[request.Name]
	if !ok {
		result.Reason = "unsupported action"
		return r.finish(ctx, request.ID, hash, result)
	}
	if err := handler.Validate(ctx, request); err != nil {
		result.Reason = "request validation failed"
		return r.finish(ctx, request.ID, hash, result)
	}
	if err := handler.Authorize(ctx, request); err != nil {
		result.Reason = "permission denied"
		return r.finish(ctx, request.ID, hash, result)
	}
	if err := handler.Execute(ctx, request); err != nil {
		result.Status = "uncertain"
		result.Reason = "action outcome is uncertain"
	} else {
		result.Status = "succeeded"
	}
	return r.finish(ctx, request.ID, hash, result)
}

// existing reads an identity without claiming it. It lets waiting actions replay
// durable results and report hash conflicts without creating a new journal row.
func (r *Runner) existing(ctx context.Context, request Request, hash string) *Outcome {
	var oldHash, status, reason string
	err := r.db.QueryRowContext(ctx, `SELECT request_hash,status,reason FROM action_runs WHERE id=?`, request.ID).Scan(&oldHash, &status, &reason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return &Outcome{ID: request.ID, Name: request.Name, Status: "uncertain", Reason: "action outcome could not be read"}
	}
	if oldHash != hash {
		conflict := Outcome{ID: request.ID, Name: request.Name, Status: "rejected", Reason: "action ID reused with different request"}
		if !r.audit(ctx, -1, request, conflict) {
			conflict.Status, conflict.Reason = "uncertain", "identity conflict could not be audited"
		}
		return &conflict
	}
	return &Outcome{ID: request.ID, Name: request.Name, Status: status, Reason: reason}
}

// claim inserts the immutable identity before validation or authorization.
// A matching existing identity returns its durable outcome without handler calls.
func (r *Runner) claim(ctx context.Context, request Request, hash string) (bool, *Outcome) {
	result, err := r.db.ExecContext(ctx, `INSERT INTO action_runs(id,name,request_hash,status,reason,updated_at)
		VALUES(?,?,?,'running','',?) ON CONFLICT(id) DO NOTHING`,
		request.ID, request.Name, hash, r.timestamp())
	if err != nil {
		return false, nil
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return false, nil
	}
	if inserted == 1 {
		return true, nil
	}
	return false, r.existing(ctx, request, hash)
}

func (r *Runner) record(ctx context.Context, request Request, hash string, outcome Outcome) Outcome {
	claimed, existing := r.claim(ctx, request, hash)
	if existing != nil {
		return *existing
	}
	if !claimed {
		outcome.Status, outcome.Reason = "uncertain", "action outcome could not be journaled"
		return outcome
	}
	return r.finish(ctx, request.ID, hash, outcome)
}

func (r *Runner) finish(ctx context.Context, id, hash string, outcome Outcome) Outcome {
	result, err := r.db.ExecContext(ctx, `UPDATE action_runs SET status=?,reason=?,updated_at=?
		WHERE id=? AND request_hash=? AND status='running'`, outcome.Status, outcome.Reason, r.timestamp(), id, hash)
	if err == nil {
		var rows int64
		rows, err = result.RowsAffected()
		if err == nil && rows != 1 {
			err = errors.New("action journal claim changed")
		}
	}
	if err != nil {
		outcome.Status, outcome.Reason = "uncertain", "action outcome could not be journaled"
	}
	return outcome
}

func (r *Runner) audit(ctx context.Context, index int, request Request, outcome Outcome) bool {
	_, err := r.db.ExecContext(ctx, `INSERT INTO action_audit(request_index,action_id,name,status,reason,created_at) VALUES(?,?,?,?,?,?)`,
		index, request.ID, request.Name, outcome.Status, outcome.Reason, r.timestamp())
	return err == nil
}

func (r *Runner) timestamp() string { return r.now().UTC().Format(time.RFC3339Nano) }

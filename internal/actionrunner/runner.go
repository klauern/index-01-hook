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
	"sort"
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

// Outcome is an auditable terminal or uncertain result.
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
	for _, q := range []string{`PRAGMA journal_mode=WAL`, `PRAGMA busy_timeout=5000`, `CREATE TABLE IF NOT EXISTS action_runs (id TEXT PRIMARY KEY, name TEXT NOT NULL, request_hash TEXT NOT NULL, status TEXT NOT NULL CHECK(status IN ('running','succeeded','rejected','failed','uncertain')), reason TEXT NOT NULL, updated_at TEXT NOT NULL)`} {
		if _, err = db.ExecContext(ctx, q); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("initialize action journal: %w", err)
		}
	}
	return &Runner{db: db, registry: registry, now: time.Now}, nil
}

// Close closes the journal.
func (r *Runner) Close() error { return r.db.Close() }

// Run processes independent actions and gates dependent actions on prerequisite success.
func (r *Runner) Run(ctx context.Context, requests []Request) []Outcome {
	out := make([]Outcome, len(requests))
	positions := make(map[string]int, len(requests))
	for i, q := range requests {
		out[i] = Outcome{ID: q.ID, Name: q.Name, Status: "rejected", Reason: "invalid or duplicate action identity"}
		if q.ID != "" {
			if _, ok := positions[q.ID]; !ok {
				positions[q.ID] = i
			} else {
				positions[q.ID] = -1
			}
		}
	}
	for i, q := range requests {
		if q.ID == "" || q.Name == "" || positions[q.ID] != i {
			continue
		}
		if err := validateDeps(q, positions); err != nil {
			out[i].Reason = err.Error()
		}
	}
	visited := make([]bool, len(requests))
	visiting := make([]bool, len(requests))
	var run func(int)
	run = func(i int) {
		if visited[i] || i < 0 {
			return
		}
		q := requests[i]
		if positions[q.ID] != i {
			return
		}
		if visiting[i] {
			out[i].Reason = "dependency cycle"
			visited[i] = true
			return
		}
		visiting[i] = true
		for _, dep := range q.DependsOn {
			j, ok := positions[dep]
			if !ok || j < 0 {
				out[i].Reason = "invalid dependency"
				visited[i] = true
				visiting[i] = false
				return
			}
			run(j)
			if out[j].Status != "succeeded" {
				out[i].Reason = "dependency " + dep + " did not succeed"
				visited[i] = true
				visiting[i] = false
				return
			}
		}
		if out[i].Reason != "invalid or duplicate action identity" && out[i].Reason != "" {
			visited[i] = true
			visiting[i] = false
			return
		}
		out[i] = r.runOne(ctx, q)
		visited[i] = true
		visiting[i] = false
	}
	for i := range requests {
		run(i)
	}
	return out
}
func validateDeps(q Request, positions map[string]int) error {
	seen := map[string]bool{}
	for _, d := range q.DependsOn {
		if d == q.ID || seen[d] {
			return errors.New("invalid dependency graph")
		}
		seen[d] = true
		if _, ok := positions[d]; !ok {
			return errors.New("invalid dependency graph")
		}
	}
	return nil
}
func (r *Runner) runOne(ctx context.Context, q Request) Outcome {
	result := Outcome{ID: q.ID, Name: q.Name, Status: "rejected"}
	h, ok := r.registry[q.Name]
	if !ok {
		result.Reason = "unsupported action"
		return r.persist(ctx, q, result)
	}
	if err := h.Validate(ctx, q); err != nil {
		result.Reason = "request validation failed"
		return r.persist(ctx, q, result)
	}
	if err := h.Authorize(ctx, q); err != nil {
		result.Reason = "permission denied"
		return r.persist(ctx, q, result)
	}
	requestBytes, _ := json.Marshal(q)
	digest := sha256.Sum256(requestBytes)
	hash := hex.EncodeToString(digest[:])
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		result.Status = "uncertain"
		result.Reason = "journal unavailable"
		return result
	}
	defer tx.Rollback()
	var oldHash, oldStatus, oldReason string
	err = tx.QueryRowContext(ctx, `SELECT request_hash,status,reason FROM action_runs WHERE id=?`, q.ID).Scan(&oldHash, &oldStatus, &oldReason)
	if err == nil {
		if oldHash != hash {
			result.Reason = "action ID reused with different request"
		} else {
			result.Status = oldStatus
			result.Reason = oldReason
		}
		return result
	}
	if !errors.Is(err, sql.ErrNoRows) {
		result.Status = "uncertain"
		result.Reason = "journal unavailable"
		return result
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO action_runs(id,name,request_hash,status,reason,updated_at) VALUES(?,?,?,'running','',?)`, q.ID, q.Name, hash, r.now().UTC().Format(time.RFC3339Nano)); err != nil {
		result.Status = "uncertain"
		result.Reason = "journal unavailable"
		return result
	}
	if err = tx.Commit(); err != nil {
		result.Status = "uncertain"
		result.Reason = "journal unavailable"
		return result
	}
	// A crash after this durable claim remains running and is never blindly replayed.
	if err = h.Execute(ctx, q); err != nil {
		result.Status = "uncertain"
		result.Reason = "action outcome is uncertain"
	} else {
		result.Status = "succeeded"
	}
	return r.finish(ctx, q, hash, result)
}
func (r *Runner) persist(ctx context.Context, q Request, o Outcome) Outcome {
	requestBytes, _ := json.Marshal(q)
	digest := sha256.Sum256(requestBytes)
	_, err := r.db.ExecContext(ctx, `INSERT INTO action_runs(id,name,request_hash,status,reason,updated_at) VALUES(?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`, q.ID, q.Name, hex.EncodeToString(digest[:]), o.Status, o.Reason, r.now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		o.Status = "uncertain"
		o.Reason = "journal unavailable"
	}
	return o
}
func (r *Runner) finish(ctx context.Context, q Request, hash string, o Outcome) Outcome {
	_, err := r.db.ExecContext(ctx, `UPDATE action_runs SET status=?,reason=?,updated_at=? WHERE id=? AND request_hash=? AND status='running'`, o.Status, o.Reason, r.now().UTC().Format(time.RFC3339Nano), q.ID, hash)
	if err != nil {
		o.Status = "uncertain"
		o.Reason = "outcome could not be journaled"
	}
	return o
}

// StableOrder returns action IDs in lexical order for deterministic audit display.
func StableOrder(out []Outcome) {
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
}

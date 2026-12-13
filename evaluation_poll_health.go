package main

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

type evaluationPollHealth struct {
	LastAttemptAt *time.Time `json:"last_attempt_at"`
	LastSuccessAt *time.Time `json:"last_success_at"`
	LastOutcome   string     `json:"last_outcome"`
}

func (s *Store) evaluationPollHealth(ctx context.Context) (evaluationPollHealth, error) {
	var result evaluationPollHealth
	var attempt, success sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT last_attempt_at, last_success_at, last_outcome FROM evaluation_poll_health WHERE id = 1`).Scan(&attempt, &success, &result.LastOutcome)
	if err != nil {
		return evaluationPollHealth{}, fmt.Errorf("read evaluation poll health: %w", err)
	}
	if attempt.Valid {
		value, err := time.Parse(time.RFC3339Nano, attempt.String)
		if err != nil {
			return evaluationPollHealth{}, fmt.Errorf("parse evaluation poll attempt: %w", err)
		}
		result.LastAttemptAt = &value
	}
	if success.Valid {
		value, err := time.Parse(time.RFC3339Nano, success.String)
		if err != nil {
			return evaluationPollHealth{}, fmt.Errorf("parse evaluation poll success: %w", err)
		}
		result.LastSuccessAt = &value
	}
	return result, nil
}

func (s *Store) recordEvaluationPollAttempt(ctx context.Context) (int64, error) {
	var sequence int64
	err := s.db.QueryRowContext(ctx, `UPDATE evaluation_poll_health SET last_attempt_at = ?, last_outcome = 'in_progress', attempt_sequence = attempt_sequence + 1 WHERE id = 1 RETURNING attempt_sequence`, s.now().UTC().Format(time.RFC3339Nano)).Scan(&sequence)
	if err != nil {
		return 0, fmt.Errorf("record evaluation poll attempt: %w", err)
	}
	return sequence, nil
}

func (s *Store) recordEvaluationPollOutcome(ctx context.Context, sequence int64, success bool) error {
	outcome := "failure"
	if success {
		outcome = "success"
	}
	completed := s.now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `UPDATE evaluation_poll_health SET last_outcome = ?, last_success_at = CASE WHEN ? = 'success' THEN ? ELSE last_success_at END WHERE id = 1 AND attempt_sequence = ?`, outcome, outcome, completed, sequence)
	if err != nil {
		return fmt.Errorf("record evaluation poll outcome: %w", err)
	}
	return nil
}

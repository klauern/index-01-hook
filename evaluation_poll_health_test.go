package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestEvaluationPollHealthSuccessFailureAndRedaction(t *testing.T) {
	store, _ := configureEvidenceStore(t, 24*time.Hour)
	first := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	store.now = func() time.Time { return first }
	seq, err := store.recordEvaluationPollAttempt(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return first.Add(time.Minute) }
	if err := store.recordEvaluationPollOutcome(context.Background(), seq, true); err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return first.Add(2 * time.Minute) }
	seq, err = store.recordEvaluationPollAttempt(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.recordEvaluationPollOutcome(context.Background(), seq, false); err != nil {
		t.Fatal(err)
	}
	health, err := store.evaluationPollHealth(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if health.LastOutcome != "failure" || health.LastAttemptAt == nil || !health.LastAttemptAt.Equal(first.Add(2*time.Minute)) || health.LastSuccessAt == nil || !health.LastSuccessAt.Equal(first.Add(time.Minute)) {
		t.Fatalf("unexpected health: %+v", health)
	}
	encoded, err := json.Marshal(health)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"fixture-token", "error", "transcription", "secret"} {
		if strings.Contains(strings.ToLower(string(encoded)), forbidden) {
			t.Fatalf("health disclosed %q: %s", forbidden, encoded)
		}
	}
}

func TestEvaluationPollHealthStaleAttemptCannotOverwriteCurrent(t *testing.T) {
	store, _ := configureEvidenceStore(t, 24*time.Hour)
	ctx := context.Background()
	stale, err := store.recordEvaluationPollAttempt(ctx)
	if err != nil {
		t.Fatal(err)
	}
	current, err := store.recordEvaluationPollAttempt(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.recordEvaluationPollOutcome(ctx, current, true); err != nil {
		t.Fatal(err)
	}
	if err := store.recordEvaluationPollOutcome(ctx, stale, false); err != nil {
		t.Fatal(err)
	}
	health, err := store.evaluationPollHealth(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if health.LastOutcome != "success" || health.LastSuccessAt == nil {
		t.Fatalf("stale attempt overwrote current result: %+v", health)
	}
}

func TestEvaluationPollHealthCanceledCollectionIsNotLeftFailed(t *testing.T) {
	store, _ := configureEvidenceStore(t, 24*time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := collectEvaluationObservations(ctx, store, nil)
	if err == nil {
		t.Fatal("expected canceled collection error")
	}
	health, err := store.evaluationPollHealth(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if health.LastOutcome != "failure" {
		t.Fatalf("completed canceled attempt should be failed, got %q", health.LastOutcome)
	}
}

func TestEvaluationPollHealthInterruptedAttemptRemainsInProgress(t *testing.T) {
	store, _ := configureEvidenceStore(t, 24*time.Hour)
	if _, err := store.recordEvaluationPollAttempt(context.Background()); err != nil {
		t.Fatal(err)
	}
	health, err := store.evaluationPollHealth(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if health.LastOutcome != "in_progress" {
		t.Fatalf("interrupted attempt outcome = %q", health.LastOutcome)
	}
}

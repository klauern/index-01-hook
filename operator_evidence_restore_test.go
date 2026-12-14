package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestEvidenceBackupRestorePreservesRetainedEvidenceAndExpiry(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	backupPath := filepath.Join(directory, "backup.db")
	restoredPath := filepath.Join(directory, "restored", "database.db")
	store, clock := configureEvidenceStore(t, 24*time.Hour)
	receipt := saveQueueRecording(t, store, "Move this task")
	freezeQueueItems(t, store, "worker", []QueuedItem{{Kind: ItemKindTask, Title: "Task"}})
	completeEvidenceDelivery(t, store)
	marker, _ := tickTickMarker(queueTestHash, 0)
	observation := EvaluationObservation{TaskID: "task-1", ProjectID: "project-2", Marker: marker, ObservedAt: clock.Time(), Status: "verified"}
	if err := store.SaveEvaluationObservations(ctx, []EvaluationObservation{observation}); err != nil {
		t.Fatal(err)
	}
	original := readEvidence(t, store)
	if len(original) != 1 || original[0].Transcript != "Move this task" || len(original[0].Deliveries) != 1 || !reflect.DeepEqual(original[0].Deliveries[0].Observation, &observation) {
		t.Fatal("fixture evidence was not populated")
	}
	if err := store.Backup(ctx, backupPath); err != nil {
		t.Fatalf("backup retained evidence: %v", err)
	}
	if err := os.Mkdir(filepath.Dir(restoredPath), 0o700); err != nil {
		t.Fatalf("create restore directory: %v", err)
	}
	clock.Advance(time.Hour)
	if err := restoreDatabase(restoredPath, backupPath, clock.Time()); err != nil {
		t.Fatalf("restore backup: %v", err)
	}
	restored, err := openStore(ctx, restoredPath, clock.Time)
	if err != nil {
		t.Fatalf("open restored database: %v", err)
	}
	t.Cleanup(func() { checkTestClose(t, restored) })
	got := readEvidence(t, restored)
	if !reflect.DeepEqual(got, original) {
		t.Fatal("restore changed retained evidence")
	}
	clock.Advance(23 * time.Hour)
	if deleted, err := restored.PurgeExpiredEvaluationEvidence(ctx); err != nil || deleted != 1 {
		t.Fatalf("restored evidence expiry purge = %d, %v", deleted, err)
	}
	if got := readEvidence(t, restored); len(got) != 0 {
		t.Fatalf("expired restored evidence count = %d", len(got))
	}
	var recordingCount int
	if err := restored.db.QueryRow(`SELECT count(*) FROM recordings WHERE id = ?`, receipt.ID).Scan(&recordingCount); err != nil || recordingCount != 1 {
		t.Fatalf("recording count after evidence expiry = %d, %v", recordingCount, err)
	}
}

func TestOperatorEvidenceBackupRestoreStreamIntoFreshDatabase(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source.db")
	target := filepath.Join(t.TempDir(), "restored.db")
	func() {
		store, err := OpenStore(t.Context(), source)
		if err != nil {
			t.Fatal(err)
		}
		defer checkTestClose(t, store)
		if err := store.ConfigureEvaluationCapture(24 * time.Hour); err != nil {
			t.Fatal(err)
		}
		saveQueueRecording(t, store, "Move this task")
		freezeQueueItems(t, store, "worker", []QueuedItem{{Kind: ItemKindTask, Title: "Task"}})
		completeEvidenceDelivery(t, store)
	}()

	status := func(path string) evaluationExportStatus {
		t.Helper()
		var output bytes.Buffer
		if err := execute(discardLogger(), []string{"evaluation-status"}, databaseEnvironment(path), &output); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(output.String(), "Move this task") || strings.Contains(output.String(), queueTestHash) {
			t.Fatal("evaluation-status disclosed private evidence")
		}
		var counts evaluationExportStatus
		decoder := json.NewDecoder(&output)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&counts); err != nil {
			t.Fatal(err)
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			t.Fatal("unexpected data after evaluation-status response")
		}
		return counts
	}
	before := status(source)
	if before.Recordings != 1 || before.OriginalInputs != 1 || before.FrozenExtractions != 1 || before.DeliveryItems != 1 {
		t.Fatalf("unexpected source counts: %+v", before)
	}
	var stream bytes.Buffer
	if err := execute(discardLogger(), []string{"backup", "-"}, databaseEnvironment(source), &stream); err != nil {
		t.Fatal(err)
	}
	if err := executeWithInput(discardLogger(), []string{"restore", "-"}, databaseEnvironment(target), &stream, io.Discard); err != nil {
		t.Fatal(err)
	}
	if after := status(target); after != before {
		t.Fatalf("restored counts = %+v, want %+v", after, before)
	}
}

func TestEvidenceRejectedRestorePreservesDatabaseAndEvidence(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "database.db")
	clock := &adjustableClock{now: time.Date(2026, time.August, 12, 12, 0, 0, 0, time.UTC)}
	store, err := openStore(ctx, path, clock.Time)
	if err != nil {
		t.Fatal(err)
	}
	originalStore := store
	t.Cleanup(func() {
		if originalStore != nil {
			checkTestClose(t, originalStore)
		}
	})
	if err := store.ConfigureEvaluationCapture(24 * time.Hour); err != nil {
		t.Fatal(err)
	}
	saveQueueRecording(t, store, "Move this task")
	freezeQueueItems(t, store, "worker", []QueuedItem{{Kind: ItemKindTask, Title: "Task"}})
	completeEvidenceDelivery(t, store)
	before := readEvidence(t, store)
	if len(before) != 1 || before[0].Transcript != "Move this task" || len(before[0].Deliveries) != 1 {
		t.Fatal("fixture evidence was not populated")
	}
	backupPath := filepath.Join(t.TempDir(), "invalid.db")
	if err := os.WriteFile(backupPath, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkTestClose(t, store)
	originalStore = nil
	clock.Advance(time.Hour)
	if err := restoreDatabase(path, backupPath, clock.Time()); err == nil {
		t.Fatal("restore accepted an invalid database")
	}
	// Force validation to fail after replacement, not just before installation.
	empty, _ := newQueueStore(t)
	replacement := filepath.Join(t.TempDir(), "replacement.db")
	if err := empty.Backup(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	installed := false
	err = restoreDatabaseWithValidator(path, replacement, clock.Time(), func(candidate string) error {
		if candidate == path {
			installed = true
			return os.ErrInvalid
		}
		return validateSQLiteBackup(candidate)
	})
	if err == nil || !installed {
		t.Fatal("restore did not reach the installation rollback path")
	}
	store, err = openStore(ctx, path, clock.Time)
	if err != nil {
		t.Fatalf("reopen database after rejected restore: %v", err)
	}
	t.Cleanup(func() { checkTestClose(t, store) })
	after := readEvidence(t, store)
	if !reflect.DeepEqual(after, before) {
		t.Fatal("rejected restore changed evidence")
	}
	var count int
	if err := store.db.QueryRow(`SELECT count(*) FROM recordings`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("recordings after rejected restore = %d, %v", count, err)
	}
}

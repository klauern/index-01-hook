package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauern/index-01-hook/internal/evalcorpus"
)

func privateLedger(t *testing.T, expiry time.Time) string {
	t.Helper()
	archive := []recording{{Fingerprint: strings.Repeat("a", 64), Transcript: "Synthetic fixture transcript", ExpiresAt: expiry}}
	raw, err := json.Marshal(archive)
	if err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(compact.Bytes()))
	data, err := json.Marshal(map[string]any{"type": "routing_feedback_ledger", "collected_at": "2026-09-08T12:00:00Z", "evidence_archive": archive, "latest_snapshot_digest": digest, "observations": []any{}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ledger.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPrivateFilesRequirePrivateRegularFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private")
	if err := os.WriteFile(path, []byte("secret"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readPrivate(path); err == nil {
		t.Fatal("readPrivate accepted a group-readable file")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := readPrivate(path); err != nil || string(got) != "secret" {
		t.Fatalf("readPrivate = %q, %v", got, err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readPrivate(link); err == nil {
		t.Fatal("readPrivate accepted a symlink")
	}
}

func TestWritePrivateDoesNotOverwriteAndUsesPrivateMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "output.json")
	if err := writePrivate(path, map[string]string{"value": "synthetic"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePrivate(path, map[string]string{"value": "replacement"}); err == nil {
		t.Fatal("writePrivate overwrote existing output")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("existing output changed")
	}
}

func TestOpenSessionRefreshExpiryAndJournalClassification(t *testing.T) {
	now := time.Date(2026, 9, 8, 13, 0, 0, 0, time.UTC)
	ledger := privateLedger(t, now.Add(time.Hour))
	journal := filepath.Join(t.TempDir(), "reviews.json")
	entries := evalcorpus.Reviews{
		{Key: "stale-key", Revision: 1, At: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour), Decision: "approve", Category: "route"},
		{Key: "expired-key", Revision: 1, At: now.Add(-2 * time.Hour), ExpiresAt: now.Add(-time.Minute), Decision: "approve", Category: "route"},
	}
	data, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal, data, 0600); err != nil {
		t.Fatal(err)
	}
	first, err := openSession(ledger, journal, now)
	if err != nil {
		t.Fatal(err)
	}
	if first.stale != 1 || first.expired != 1 {
		t.Fatalf("classification stale=%d expired=%d", first.stale, first.expired)
	}
	second, err := openSession(ledger, journal, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if second.stale != 1 || second.expired != 1 {
		t.Fatalf("refresh changed classification: stale=%d expired=%d", second.stale, second.expired)
	}
	if _, err := openSession(ledger, "", now.Add(2*time.Hour)); err == nil {
		t.Fatal("openSession accepted expired evidence")
	}
}

func TestOpenSessionRejectsChangedIdentityAndDigest(t *testing.T) {
	now := time.Date(2026, 9, 8, 13, 0, 0, 0, time.UTC)
	ledger := privateLedger(t, now.Add(time.Hour))
	data, err := os.ReadFile(ledger)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data, []byte("Synthetic fixture transcript"), []byte("Changed fixture identity"), 1)
	changed := filepath.Join(t.TempDir(), "changed.json")
	if err := os.WriteFile(changed, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openSession(changed, "", now); err == nil {
		t.Fatal("openSession accepted archive identity with stale digest")
	}
}

func TestReviewedDoesNotMutateApprovedSource(t *testing.T) {
	original := evalcorpus.Corpus{}
	s := &session{source: original, now: time.Now(), reviews: evalcorpus.Reviews{}}
	before, _ := json.Marshal(s.source)
	for range 2 {
		if _, err := s.reviewed(); err != nil {
			t.Fatal(err)
		}
	}
	after, _ := json.Marshal(s.source)
	if !bytes.Equal(before, after) {
		t.Fatal("reviewed mutated the source corpus")
	}
}

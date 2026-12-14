package evalcorpus

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func reviewFixture() (Corpus, Example, Target) {
	fp := strings.Repeat("a", 64)
	c := Corpus{FormatVersion: Version, Type: CorpusType, Source: Source{Kind: "synthetic", SHA256: strings.Repeat("b", 64), CollectedAt: "2026-09-08T12:00:00Z"}, Routing: routing(), Examples: []Example{{ID: "recording-" + fp, RecordingFingerprint: fp, Split: "development", Input: Input{Text: "fixture transcript", Provenance: "synthetic"}, Targets: []Target{{TaskID: "task-1", ItemIndex: 0, Title: "Fixture title", Kind: "task", ObservedProjectID: "work", Label: Label{Status: "unlabeled", Basis: "missing"}}}, Blockers: []string{}}}}
	e := c.Examples[0]
	return c, e, e.Targets[0]
}
func TestReviewKeyExcludesVolatileIdentity(t *testing.T) {
	_, e, target := reviewFixture()
	key := ReviewKey(e, target)
	changed := e
	changed.ID = "changed"
	if ReviewKey(changed, target) != key {
		t.Fatal("example ID changed review key")
	}
	changed.Input.Text += " changed"
	if ReviewKey(changed, target) == key {
		t.Fatal("input change did not change review key")
	}
}
func TestReviewDecideApplyUndoAndCopy(t *testing.T) {
	c, e, target := reviewFixture()
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	expiry := now.Add(24 * time.Hour)
	journal, err := (Reviews{}).Decide(e, target, "approve", "route", "", now, expiry)
	if err != nil {
		t.Fatal(err)
	}
	out, err := journal.Apply(c, now)
	if err != nil {
		t.Fatal(err)
	}
	if out.Examples[0].Targets[0].Label.Status != "approved" {
		t.Fatal("approval not applied")
	}
	if c.Examples[0].Targets[0].Label.Status != "unlabeled" {
		t.Fatal("Apply mutated source corpus")
	}
	journal, err = journal.Decide(e, target, "undo", "route", "", now.Add(time.Hour), expiry)
	if err != nil {
		t.Fatal(err)
	}
	out, err = journal.Apply(c, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if out.Examples[0].Targets[0].Label.Status != "unlabeled" {
		t.Fatal("undo did not restore source label")
	}
	latest, ok := journal.Latest(ReviewKey(e, target))
	if !ok || latest.Revision != 2 {
		t.Fatal("Latest did not return newest revision")
	}
}
func TestReviewRejectsMalformedStaleAndFutureJournal(t *testing.T) {
	c, e, target := reviewFixture()
	now := time.Now().UTC()
	expiry := now.Add(time.Hour)
	entry := Review{Key: "bad", Revision: 1, At: now, ExpiresAt: expiry, Decision: "skip", Category: "route"}
	if _, err := (Reviews{entry}).Apply(c, now); err == nil {
		t.Fatal("malformed key accepted")
	}
	entry.Key = strings.Repeat("c", 64)
	if _, err := (Reviews{entry}).Apply(c, now); err == nil {
		t.Fatal("stale active review accepted")
	}
	future := entry
	future.Key = ReviewKey(e, target)
	future.At = now.Add(time.Minute)
	future.ExpiresAt = future.At.Add(time.Hour)
	if _, err := (Reviews{future}).Apply(c, now); err == nil {
		t.Fatal("future review accepted")
	}
	undo := Review{Key: entry.Key, Revision: 1, At: now, ExpiresAt: expiry, Decision: "undo", Category: "title"}
	if err := validateJournal(Reviews{undo}); err == nil {
		t.Fatal("undo without active category accepted")
	}
	if _, err := (Reviews{}).Decide(e, target, "skip", "route", "", time.Time{}, expiry); err == nil {
		t.Fatal("zero decision time accepted")
	}
}
func TestReviewCategoriesAndSkip(t *testing.T) {
	c, e, target := reviewFixture()
	now := time.Now().UTC()
	expiry := now.Add(time.Hour)
	reviews, err := (Reviews{}).Decide(e, target, "approve", "route", "", now, expiry)
	if err != nil {
		t.Fatal(err)
	}
	reviews, err = reviews.Decide(e, target, "correct", "title", "", now.Add(time.Minute), expiry)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reviews.Active(ReviewKey(e, target), "route"); !ok {
		t.Fatal("title correction removed active route decision")
	}
	out, err := reviews.Apply(c, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if out.Examples[0].Targets[0].Label.Status != "approved" {
		t.Fatal("route decision was not preserved")
	}
	skip, err := (Reviews{}).Decide(e, target, "skip", "route", "", now, expiry)
	if err != nil {
		t.Fatal(err)
	}
	out, err = skip.Apply(c, now)
	if err != nil {
		t.Fatal(err)
	}
	if out.Examples[0].Targets[0].Label.Status != "unlabeled" {
		t.Fatal("skip did not retain unlabeled route")
	}
}
func TestReviewPreservesSourceReviewAndBlocksApproval(t *testing.T) {
	c, e, target := reviewFixture()
	now := time.Now().UTC()
	expiry := now.Add(time.Hour)
	for _, label := range []Label{{ProjectID: "work", Status: "approved", Basis: "candidate_review"}, {Status: "blocked", Basis: "candidate_review_rejected"}} {
		c2 := c
		c2.Examples = append([]Example(nil), c.Examples...)
		c2.Examples[0].Targets = append([]Target(nil), c.Examples[0].Targets...)
		c2.Examples[0].Targets[0].Label = label
		journal, err := (Reviews{}).Decide(c2.Examples[0], c2.Examples[0].Targets[0], "skip", "route", "", now, expiry)
		if err != nil {
			t.Fatal(err)
		}
		out, err := journal.Apply(c2, now)
		if err != nil {
			t.Fatal(err)
		}
		if out.Examples[0].Targets[0].Label != label {
			t.Fatal("explicit source review was replaced")
		}
	}
	c.Examples[0].Blockers = []string{"unresolved"}
	journal, err := (Reviews{}).Decide(e, target, "approve", "route", "", now, expiry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = journal.Apply(c, now); err == nil {
		t.Fatal("approved target with blockers")
	}
}
func TestReviewRejectsMalformedFieldsAndExpiryExtension(t *testing.T) {
	c, e, target := reviewFixture()
	now := time.Now().UTC()
	expiry := now.Add(time.Hour)
	reviews, err := (Reviews{}).Decide(e, target, "skip", "route", "", now, expiry)
	if err != nil {
		t.Fatal(err)
	}
	bad := append(Reviews(nil), reviews...)
	bad[0].Decision = "bogus"
	if _, err = bad.Apply(c, now); err == nil {
		t.Fatal("malformed decision accepted")
	}
	if _, err = reviews.Decide(e, target, "undo", "route", "", now.Add(time.Minute), expiry.Add(time.Minute)); err == nil {
		t.Fatal("expiry extension accepted")
	}
	data, err := json.Marshal(reviews)
	if err != nil {
		t.Fatal(err)
	}
	var fields []map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		t.Fatal("invalid journal JSON")
	}
	for _, name := range []string{"key", "revision", "at", "expires_at", "decision", "category", "project_id"} {
		if _, ok := fields[0][name]; !ok {
			t.Fatalf("missing JSON field %q", name)
		}
	}
}
func TestReviewKeyStableAcrossRepeatedImport(t *testing.T) {
	fp := strings.Repeat("d", 64)
	source := fixtureSnapshot(fixtureCandidate("task-repeat", "work", fp, 0))
	first, err := Import(source)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Import(source)
	if err != nil {
		t.Fatal(err)
	}
	if ReviewKey(first.Examples[0], first.Examples[0].Targets[0]) != ReviewKey(second.Examples[0], second.Examples[0].Targets[0]) {
		t.Fatal("repeated import changed review identity")
	}
}

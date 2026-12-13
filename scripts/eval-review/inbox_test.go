package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauern/index-01-hook/internal/evalcorpus"
)

func TestInboxTemplateStartsAtRevisionZeroAndDecidesSafely(t *testing.T) {
	fp := strings.Repeat("a", 64)
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	route := &evalcorpus.RoutingConfig{Clock: now.Format(time.RFC3339), TimeZone: "UTC", Aliases: map[string]string{}, DefaultProjectID: "work", NoteProjectID: "work"}
	e := evalcorpus.Example{ID: "recording-" + fp, RecordingFingerprint: fp, Split: "development", Input: evalcorpus.Input{Text: "fixture original", Provenance: "original"}, Routing: route, Targets: []evalcorpus.Target{{TaskID: "task-1", ItemIndex: 0, Title: "Fixture", Kind: "task", ObservedProjectID: "work", Label: evalcorpus.Label{Status: "unlabeled", Basis: "missing"}}}, Blockers: []string{}}
	c := evalcorpus.Corpus{FormatVersion: 1, Type: evalcorpus.CorpusType, Source: evalcorpus.Source{Kind: "snapshot", SHA256: strings.Repeat("b", 64), CollectedAt: now.Format(time.RFC3339)}, Examples: []evalcorpus.Example{e}}
	key := evalcorpus.ReviewKey(e, e.Targets[0])
	s := &session{source: c, records: map[string]recording{fp: {Fingerprint: fp, Transcript: "fixture original", ExpiresAt: now.Add(time.Hour), Extraction: &struct{ Items, Tasks []json.RawMessage }{Items: []json.RawMessage{json.RawMessage(`{"title":"Fixture"}`)}}}}, reviews: evalcorpus.Reviews{}, now: now}
	path := filepath.Join(t.TempDir(), "card.json")
	if err := s.inbox(path, ""); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("private card: %v %v", info, err)
	}
	var card inboxCard
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &card); err != nil {
		t.Fatal(err)
	}
	if len(card.Items) != 1 || card.Items[0].DecisionTemplate.Decision != "" || card.Items[0].DecisionTemplate.Revision == nil || *card.Items[0].DecisionTemplate.Revision != 0 {
		t.Fatalf("unsafe template: %+v", card.Items)
	}
	d := card.Items[0].DecisionTemplate
	d.Decision = "approve"
	decision, _ := json.Marshal(d)
	out := filepath.Join(t.TempDir(), "journal.json")
	if err := s.decide(decision, out); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(out)
	var got evalcorpus.Reviews
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Key != key || got[0].Revision != 1 {
		t.Fatalf("decision from template: %+v", got)
	}
}

func TestInboxFocusShowsSiblingsAndUsesArchiveProject(t *testing.T) {
	fp := strings.Repeat("c", 64)
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	e := evalcorpus.Example{ID: "recording-" + fp, RecordingFingerprint: fp, Split: "development", Input: evalcorpus.Input{Text: "fixture", Provenance: "original"}, Targets: []evalcorpus.Target{{TaskID: "one", ItemIndex: 0, Label: evalcorpus.Label{Status: "approved", Basis: "event_review"}}, {TaskID: "two", ItemIndex: 1, Label: evalcorpus.Label{Status: "unlabeled", Basis: "missing"}}}, Blockers: []string{}}
	key := evalcorpus.ReviewKey(e, e.Targets[1])
	s := &session{source: evalcorpus.Corpus{Examples: []evalcorpus.Example{e}}, records: map[string]recording{fp: {Fingerprint: fp, ExpiresAt: now.Add(time.Hour), Deliveries: []struct {
		Index       int    `json:"item_index"`
		Task        string `json:"task_id"`
		Project     string `json:"project_id"`
		Observation *struct {
			Project string `json:"project_id"`
			Status  string `json:"status"`
		} `json:"observation"`
		Title string `json:"title"`
	}{{Index: 0, Project: "archive-zero"}, {Index: 1, Project: "archive-one"}}}}, reviews: evalcorpus.Reviews{}, now: now}
	path := filepath.Join(t.TempDir(), "card.json")
	if err := s.inbox(path, key); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	var card inboxCard
	if err := json.Unmarshal(data, &card); err != nil {
		t.Fatal(err)
	}
	if len(card.Items) != 1 || card.Items[0].Key != key || card.Items[0].OriginalDestination != "archive-one" || card.Items[0].DecisionTemplate.Decision != "" {
		t.Fatalf("focused card: %+v", card.Items)
	}
}

func TestInboxNeverShowsHeldOutFingerprint(t *testing.T) {
	fp := ""
	for i := 0; i < 1000; i++ {
		candidate := strings.Repeat("0", 60) + fmt.Sprintf("%04x", i)
		if heldOut(candidate) {
			fp = candidate
			break
		}
	}
	if fp == "" {
		t.Fatal("could not find held-out fixture fingerprint")
	}
	s := &session{source: evalcorpus.Corpus{}, records: map[string]recording{fp: {Fingerprint: fp, Transcript: "fixture held-out", Extraction: &struct{ Items, Tasks []json.RawMessage }{Items: []json.RawMessage{json.RawMessage(`{"x":1}`)}}}}}
	if err := s.inbox(filepath.Join(t.TempDir(), "card.json"), fp); err == nil {
		t.Fatal("focused held-out fingerprint was exposed")
	}
}

func TestArchiveInboxDistinguishesMissingAndEmptyExtraction(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		extraction *struct{ Items, Tasks []json.RawMessage }
	}{{"missing", "missing_extraction", nil}, {"empty", "empty_extraction", &struct{ Items, Tasks []json.RawMessage }{Items: []json.RawMessage{}}}} {
		t.Run(tc.name, func(t *testing.T) {
			fp := strings.Repeat("d", 64)
			s := &session{records: map[string]recording{fp: {Fingerprint: fp, Transcript: "fixture transcript", Extraction: tc.extraction}}}
			path := filepath.Join(t.TempDir(), "card.json")
			if err := s.inbox(path, fp); err != nil {
				t.Fatal(err)
			}
			raw, _ := os.ReadFile(path)
			var card inboxCard
			if err := json.Unmarshal(raw, &card); err != nil {
				t.Fatal(err)
			}
			if card.Status != tc.want {
				t.Fatalf("status=%s want=%s", card.Status, tc.want)
			}
			if card.Fingerprint != fp {
				t.Fatal("transcript recording was not navigable")
			}
		})
	}
}

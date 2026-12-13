package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/klauern/index-01-hook/internal/evalcorpus"
)

func proposalFixture(t *testing.T) (*session, time.Time) {
	t.Helper()
	data, err := os.ReadFile("../../testdata/evaluation/feedback-corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	corpus, err := evalcorpus.Load(data)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC)
	return &session{source: corpus, records: map[string]recording{}, now: now}, now
}

func addProposalReview(t *testing.T, s *session, exampleIndex, targetIndex int, decision string, at time.Time) {
	t.Helper()
	e := s.source.Examples[exampleIndex]
	next, err := s.reviews.Decide(e, e.Targets[targetIndex], decision, "title", "", at, s.now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	s.reviews = next
}

func TestProposalsRequireDistinctDevelopmentRecordingsAndExcludeHeldOut(t *testing.T) {
	s, now := proposalFixture(t)
	development := []int{}
	heldOut := -1
	for i, e := range s.source.Examples {
		if e.Split == "development" && len(e.Targets) > 0 {
			development = append(development, i)
		}
		if e.Split == "held_out" && heldOut == -1 && len(e.Targets) > 0 {
			heldOut = i
		}
	}
	if len(development) < 2 || heldOut < 0 {
		t.Fatal("fixture must contain two development recordings and a held-out recording")
	}
	// A second corrected sibling in one recording must not count as a second recording.
	addProposalReview(t, s, development[0], 0, "correct", now)
	if len(s.source.Examples[development[0]].Targets) > 1 {
		addProposalReview(t, s, development[0], 1, "correct", now.Add(time.Minute))
	}
	addProposalReview(t, s, development[1], 0, "correct", now)
	addProposalReview(t, s, heldOut, 0, "correct", now)
	s.now = now.Add(2 * time.Minute)

	report, err := s.proposals()
	if err != nil {
		t.Fatal(err)
	}
	if report.Development != len(development) || len(report.Drafts) != 1 || report.Drafts[0].ID != "feedback-title" || report.Drafts[0].Recordings != 2 {
		t.Fatalf("proposal report = %+v; want one title draft from two development recordings", report)
	}
}

func TestProposalsExcludeIneligibleDevelopmentFromDraftAndInferredCounts(t *testing.T) {
	s, now := proposalFixture(t)
	index := -1
	for i, e := range s.source.Examples {
		if e.Split == "development" && len(e.Targets) > 0 && e.Targets[0].Label.Status == "inferred" {
			index = i
			break
		}
	}
	if index < 0 {
		t.Fatal("fixture must contain an inferred development recording")
	}
	addProposalReview(t, s, index, 0, "correct", now)
	s.now = now.Add(time.Minute)
	before, err := s.proposals()
	if err != nil {
		t.Fatal(err)
	}
	// A structural blocker makes this development example ineligible.
	s.source.Examples[index].Blockers = append(s.source.Examples[index].Blockers, "test_ineligible")
	after, err := s.proposals()
	if err != nil {
		t.Fatal(err)
	}
	if after.Inferred != before.Inferred-1 {
		t.Fatalf("inferred count before=%d after=%d; want ineligible recording excluded", before.Inferred, after.Inferred)
	}
	if after.Explicit != before.Explicit-1 {
		t.Fatalf("explicit count before=%d after=%d; want ineligible correction excluded", before.Explicit, after.Explicit)
	}
}

func TestProposalsRespectUndoAndSkipAndDoNotExposePayload(t *testing.T) {
	s, now := proposalFixture(t)
	development := []int{}
	for i, e := range s.source.Examples {
		if e.Split == "development" && len(e.Targets) > 0 {
			development = append(development, i)
		}
	}
	if len(development) < 2 {
		t.Fatal("fixture must contain two development recordings")
	}
	addProposalReview(t, s, development[0], 0, "correct", now)
	e := s.source.Examples[development[0]]
	s.reviews, _ = s.reviews.Decide(e, e.Targets[0], "undo", "title", "", now.Add(time.Minute), now.Add(time.Hour))
	s.now = now.Add(2 * time.Minute)
	addProposalReview(t, s, development[1], 0, "skip", now)
	s.now = now.Add(2 * time.Minute)

	report, err := s.proposals()
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Drafts) != 0 || report.Skipped == 0 {
		t.Fatalf("undo/skip were not honored: %+v", report)
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range s.source.Examples {
		if strings.Contains(string(encoded), e.Input.Text) {
			t.Fatal("proposal JSON contains a transcript")
		}
		for _, target := range e.Targets {
			if strings.Contains(string(encoded), target.TaskID) || strings.Contains(string(encoded), target.ObservedProjectID) {
				t.Fatal("proposal JSON contains task or project payload")
			}
		}
	}
}

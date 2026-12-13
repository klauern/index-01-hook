package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGateFailClosed(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*proposalReport, *comparisonAggregate, *ownerDecision)
	}{
		{"owner denial", func(_ *proposalReport, _ *comparisonAggregate, d *ownerDecision) { d.Approved = false }},
		{"missing criteria", func(_ *proposalReport, _ *comparisonAggregate, d *ownerDecision) { d.Criteria = " " }},
		{"insufficient coverage", func(_ *proposalReport, c *comparisonAggregate, d *ownerDecision) { d.MinimumHeldOut = 3 }},
		{"unscored held-out", func(_ *proposalReport, c *comparisonAggregate, _ *ownerDecision) { c.HeldOut.UnscoredCoverage = 1 }},
		{"regressions", func(_ *proposalReport, c *comparisonAggregate, _ *ownerDecision) { c.HeldOut.Regressions = 1 }},
		{"negative routing count", func(_ *proposalReport, c *comparisonAggregate, _ *ownerDecision) { c.HeldOut.RoutingChanges = -1 }},
		{"identity win only", func(_ *proposalReport, c *comparisonAggregate, _ *ownerDecision) { c.HeldOut.RoutingWins = 0 }},
		{"unrelated proposal", func(p *proposalReport, _ *comparisonAggregate, d *ownerDecision) {
			p.Drafts[0].ID = "feedback-title"
			p.Drafts[0].Category = "title"
			d.ProposalID = "feedback-title"
		}},
		{"routing wins exceed changes", func(_ *proposalReport, c *comparisonAggregate, _ *ownerDecision) { c.HeldOut.RoutingChanges = 0 }},
		{"inconsistent trials", func(_ *proposalReport, c *comparisonAggregate, _ *ownerDecision) {
			c.HeldOut.ComparableRecordings = 1
			c.HeldOut.Wins = 2
		}},
		{"trial total mismatch", func(_ *proposalReport, c *comparisonAggregate, _ *ownerDecision) { c.Trials = 2 }},
		{"missing rollback", func(_ *proposalReport, _ *comparisonAggregate, d *ownerDecision) { d.Rollback = "" }},
		{"digest mismatch", func(_ *proposalReport, _ *comparisonAggregate, d *ownerDecision) {
			d.ComparisonSHA256 = strings.Repeat("0", 64)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, c, d := gateFixture()
			tt.mutate(&p, &c, &d)
			dir := t.TempDir()
			proposalPath, comparisonPath, decisionPath, receiptPath := gateInputs(t, dir, p, c, d)
			err := gate(proposalPath, comparisonPath, decisionPath, receiptPath, d.ChangeSHA256, time.Unix(1, 0))
			if err == nil {
				t.Fatal("gate passed invalid evidence")
			}
			if tt.name == "digest mismatch" {
				if _, err := os.Stat(receiptPath); !os.IsNotExist(err) {
					t.Fatalf("expected no receipt for mismatched digest: %v", err)
				}
			} else if _, err := os.Stat(receiptPath); err != nil {
				t.Fatalf("expected blocked receipt: %v", err)
			}
		})
	}
}

func TestGateCLIRejectsMismatchedChangeArtifact(t *testing.T) {
	p, c, d := gateFixture()
	dir := t.TempDir()
	proposalPath, comparisonPath, decisionPath, receiptPath := gateInputs(t, dir, p, c, d)
	changePath := filepath.Join(dir, "change.txt")
	if err := os.WriteFile(changePath, []byte("different change"), 0600); err != nil {
		t.Fatal(err)
	}
	err := run([]string{"-input", proposalPath, "-action", "gate", "-out", receiptPath, "-decision", decisionPath, "-candidate", comparisonPath, "-change", changePath}, &strings.Builder{}, time.Unix(1, 0))
	if err == nil || err.Error() != "change does not match owner decision" {
		t.Fatalf("expected artifact mismatch rejection, got %v", err)
	}
}

func TestGateWritesMinimalValidReceipt(t *testing.T) {
	p, c, d := gateFixture()
	dir := t.TempDir()
	proposalPath, comparisonPath, decisionPath, receiptPath := gateInputs(t, dir, p, c, d)
	if err := gate(proposalPath, comparisonPath, decisionPath, receiptPath, d.ChangeSHA256, time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	data, err := readPrivate(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	var receipt map[string]any
	if err := json.Unmarshal(data, &receipt); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"proposal_id", "checked_at", "comparison_sha256", "change_sha256", "decision_sha256", "owner_approved", "passed"} {
		if _, ok := receipt[key]; !ok {
			t.Errorf("receipt missing %q", key)
		}
	}
	if len(receipt) != 7 || receipt["passed"] != true {
		t.Fatalf("unexpected receipt: %s", data)
	}
	for _, private := range []string{"private fixture transcript", "Fixture Project", "case-secret"} {
		if strings.Contains(string(data), private) {
			t.Errorf("receipt contains private content %q", private)
		}
	}
	if got := hashBytes(data); got == "" {
		t.Fatal("hashBytes returned empty digest")
	}
}

func gateFixture() (proposalReport, comparisonAggregate, ownerDecision) {
	corpus := strings.Repeat("a", 64)
	return proposalReport{Schema: "feedback-proposals-v1", CorpusSHA256: corpus, Eligible: 3, Drafts: []proposal{{ID: "feedback-route", Category: "route", Recordings: 2}}},
		comparisonAggregate{Schema: "feedback-comparison-v1", CorpusSHA256: corpus, BaselineMode: "replay", CandidateMode: "live", Trials: 1, Reports: reportDigest{Baseline: strings.Repeat("b", 64), Candidate: strings.Repeat("c", 64)}, HeldOut: comparisonCounts{RoutingWins: 1, RoutingChanges: 1, Wins: 1, ComparablePasses: 1, ComparableRecordings: 2, ComparableTrials: 2}, Development: comparisonCounts{}},
		ownerDecision{ProposalID: "feedback-route", Approved: true, Criteria: "criteria reviewed", MinimumHeldOut: 1, MinimumWins: 1, RegressionReview: "reviewed", HumanReview: "reviewed", Rollback: "restore prior change", ChangeSHA256: strings.Repeat("d", 64)}
}

func gateInputs(t *testing.T, dir string, p proposalReport, c comparisonAggregate, d ownerDecision) (string, string, string, string) {
	t.Helper()
	proposalPath := filepath.Join(dir, "proposals.json")
	comparisonPath := filepath.Join(dir, "comparison.json")
	decisionPath := filepath.Join(dir, "decision.json")
	receiptPath := filepath.Join(dir, "receipt.json")
	proposalData, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	comparisonData, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if d.ProposalSHA256 == "" {
		d.ProposalSHA256 = hashBytes(append(proposalData, '\n'))
	}
	if d.ComparisonSHA256 == "" {
		d.ComparisonSHA256 = hashBytes(append(comparisonData, '\n'))
	}
	for path, value := range map[string]any{proposalPath: p, comparisonPath: c, decisionPath: d} {
		if err := writePrivate(path, value); err != nil {
			t.Fatal(err)
		}
	}
	return proposalPath, comparisonPath, decisionPath, receiptPath
}

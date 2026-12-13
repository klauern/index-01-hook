package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
)

// A local owner attestation is evidence for human review, not deployment authority.
type ownerDecision struct {
	ProposalID       string `json:"proposal_id"`
	ProposalSHA256   string `json:"proposals_sha256"`
	ComparisonSHA256 string `json:"comparison_sha256"`
	ChangeSHA256     string `json:"change_sha256"`
	Approved         bool   `json:"approved"`
	Criteria         string `json:"criteria"`
	MinimumHeldOut   int    `json:"minimum_held_out"`
	MinimumWins      int    `json:"minimum_wins"`
	RegressionReview string `json:"regression_review"`
	HumanReview      string `json:"human_review"`
	Rollback         string `json:"rollback"`
}

func readGateFile(path string, value any) (string, error) {
	data, err := readPrivate(path)
	if err != nil {
		return "", err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(value) != nil || d.Decode(new(any)) != io.EOF {
		return "", errors.New("invalid gate input")
	}
	return hashBytes(data), nil
}

func validCounts(c comparisonCounts, trials int) bool {
	if trials < 1 || trials > 10 {
		return false
	}
	for _, n := range []int{c.Wins, c.Regressions, c.BothFail, c.ComparablePasses, c.ComparableRecordings, c.ComparableTrials, c.UnscoredCoverage, c.RoutingChanges, c.StrictItemIdentityChanges, c.ModelCalls, c.InputTokens, c.OutputTokens} {
		if n < 0 || n > 1<<40 {
			return false
		}
	}
	return c.RoutingWins >= 0 && c.RoutingWins <= c.RoutingChanges && c.RoutingWins <= c.Wins &&
		c.ComparableTrials == c.Wins+c.Regressions+c.BothFail+c.ComparablePasses &&
		c.ComparableRecordings <= c.ComparableTrials && c.ComparableTrials <= c.ComparableRecordings*trials &&
		c.RoutingChanges+c.StrictItemIdentityChanges <= c.ComparableTrials
}

func gate(proposals, comparison, decision, out, changeHash string, now time.Time) error {
	var p proposalReport
	var c comparisonAggregate
	var owner ownerDecision
	ph, err := readGateFile(proposals, &p)
	if err != nil {
		return err
	}
	ch, err := readGateFile(comparison, &c)
	if err != nil {
		return err
	}
	dh, err := readGateFile(decision, &owner)
	if err != nil {
		return err
	}
	if owner.ChangeSHA256 != changeHash {
		return errors.New("change does not match owner decision")
	}
	if p.Schema != "feedback-proposals-v1" || c.Schema != "feedback-comparison-v1" || !validSHA256(c.CorpusSHA256) || p.CorpusSHA256 != c.CorpusSHA256 || owner.ProposalSHA256 != ph || owner.ComparisonSHA256 != ch || !validSHA256(owner.ChangeSHA256) {
		return errors.New("decision must identify the exact change and matching reports")
	}
	selected := 0
	for _, draft := range p.Drafts {
		for _, b := range behaviors {
			if draft.Category == b.category && draft.ID == "feedback-"+b.category && draft.ID == owner.ProposalID && draft.Recordings >= 2 && draft.Recordings <= p.Eligible {
				selected++
			}
		}
	}
	if selected != 1 {
		return errors.New("select exactly one supported proposal")
	}
	h := c.HeldOut
	evidence := validSHA256(c.Reports.Baseline) && validSHA256(c.Reports.Candidate) && c.Reports.Baseline != c.Reports.Candidate &&
		(c.BaselineMode == "live" || c.BaselineMode == "replay") && (c.CandidateMode == "live" || c.CandidateMode == "replay") &&
		validCounts(h, c.Trials) && validCounts(c.Development, c.Trials) && h.ComparableRecordings > 0 &&
		h.ComparableTrials == h.ComparableRecordings*c.Trials && h.UnscoredCoverage == 0 && h.Regressions == 0 && c.Development.Regressions == 0
	for _, field := range []string{owner.Criteria, owner.RegressionReview, owner.HumanReview, owner.Rollback} {
		if strings.TrimSpace(field) == "" {
			evidence = false
		}
	}
	passed := evidence && owner.Approved && owner.MinimumHeldOut > 0 && h.ComparableRecordings >= owner.MinimumHeldOut && owner.MinimumWins > 0 && owner.ProposalID == "feedback-route" && h.RoutingWins >= owner.MinimumWins
	receipt := struct {
		Proposal   string    `json:"proposal_id"`
		At         time.Time `json:"checked_at"`
		Comparison string    `json:"comparison_sha256"`
		Change     string    `json:"change_sha256"`
		Decision   string    `json:"decision_sha256"`
		Approved   bool      `json:"owner_approved"`
		Passed     bool      `json:"passed"`
	}{owner.ProposalID, now.UTC(), ch, owner.ChangeSHA256, dh, owner.Approved, passed}
	if err := writePrivate(out, receipt); err != nil {
		return err
	}
	if !passed {
		return errors.New("review blocked: check approval, criteria, coverage, regressions and rollback evidence")
	}
	return nil
}

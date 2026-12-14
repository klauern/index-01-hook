package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func compareFixture(t *testing.T, mode, status string) comparisonReport {
	t.Helper()
	corpus, err := os.ReadFile("../../testdata/evaluation/feedback-corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Examples []struct {
			ID, Split string
			Input     struct {
				Provenance string `json:"provenance"`
			} `json:"input"`
		} `json:"examples"`
	}
	if err = json.Unmarshal(corpus, &c); err != nil {
		t.Fatal(err)
	}
	prompt := sha256.Sum256([]byte("repository feedback fixture prompt"))
	digest := sha256.Sum256(corpus)
	report := comparisonReport{Trials: 1, FormatVersion: 2, FixtureVersion: 1, Mode: mode, CorpusSHA256: hex.EncodeToString(digest[:]), GenerationCalls: 1, Results: []comparisonResult{}}
	for _, e := range c.Examples {
		report.Results = append(report.Results, comparisonResult{ID: e.ID, Split: e.Split, InputProvenance: e.Input.Provenance, Trial: 1, OriginalModel: "fixture-model", OriginalPromptSHA256: hex.EncodeToString(prompt[:]), EvaluationModel: "fixture-live", EvaluationPromptSHA256: hex.EncodeToString(prompt[:]), Status: status, Observed: []comparisonRoute{{Title: "Fixture item", Kind: "TASK", ProjectID: "fixture-project"}}})
	}
	return report
}
func saveCompareFixture(t *testing.T, path string, r comparisonReport) {
	t.Helper()
	b, e := json.Marshal(r)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, b, 0600); e != nil {
		t.Fatal(e)
	}
}
func TestOnlyDestinationFixCountsAsRoutingWin(t *testing.T) {
	for _, changeRoute := range []bool{false, true} {
		d := t.TempDir()
		base := compareFixture(t, "replay", "fail")
		candidate := compareFixture(t, "live", "pass")
		for i := range candidate.Results {
			item := &candidate.Results[i].Observed[0]
			if changeRoute {
				item.ProjectID = "corrected-home-route"
			} else {
				item.Title += "!"
			}
		}
		saveCompareFixture(t, d+"/base", base)
		saveCompareFixture(t, d+"/candidate", candidate)
		if err := compareReports(d+"/base", d+"/candidate", d+"/out"); err != nil {
			t.Fatal(err)
		}
		raw, err := readPrivate(d + "/out")
		if err != nil {
			t.Fatal(err)
		}
		var a comparisonAggregate
		if err := json.Unmarshal(raw, &a); err != nil {
			t.Fatal(err)
		}
		h := a.HeldOut
		if h.Wins == 0 || (changeRoute && h.RoutingWins != h.Wins) || (!changeRoute && h.RoutingWins != 0) {
			t.Fatalf("route change %t: %+v", changeRoute, h)
		}
	}
}

func TestCompareReportsWritesRedactedAggregate(t *testing.T) {
	d := t.TempDir()
	b, c, o := filepath.Join(d, "base"), filepath.Join(d, "candidate"), filepath.Join(d, "out")
	saveCompareFixture(t, b, compareFixture(t, "replay", "fail"))
	saveCompareFixture(t, c, compareFixture(t, "live", "pass"))
	if err := compareReports(b, c, o); err != nil {
		t.Fatal(err)
	}
	raw, e := readPrivate(o)
	if e != nil {
		t.Fatal(e)
	}
	var a comparisonAggregate
	if e = json.Unmarshal(raw, &a); e != nil {
		t.Fatal(e)
	}
	if a.Development.Wins == 0 || a.HumanJudgments != "not measured" || a.Reports.Baseline == "" {
		t.Fatalf("aggregate: %+v", a)
	}
	for _, secret := range []string{"corrected-home-route", "Fixture item", "fixture-project"} {
		if len(raw) == 0 || strings.Contains(string(raw), secret) {
			t.Fatalf("output disclosed %q", secret)
		}
	}
}
func TestCompareReportsRejectsCorpusMismatchDuplicateAndNoPairs(t *testing.T) {
	d := t.TempDir()
	b, c, o := filepath.Join(d, "b"), filepath.Join(d, "c"), filepath.Join(d, "o")
	base := compareFixture(t, "replay", "pass")
	cand := compareFixture(t, "live", "pass")
	saveCompareFixture(t, b, base)
	cand.CorpusSHA256 = "different"
	saveCompareFixture(t, c, cand)
	if compareReports(b, c, o) == nil {
		t.Fatal("accepted corpus mismatch")
	}
	cand = compareFixture(t, "live", "pass")
	cand.Results = append(cand.Results, cand.Results[0])
	saveCompareFixture(t, c, cand)
	if compareReports(b, c, o) == nil {
		t.Fatal("accepted duplicate result")
	}
	cand = compareFixture(t, "live", "skip")
	saveCompareFixture(t, c, cand)
	if compareReports(b, c, o) == nil {
		t.Fatal("accepted no scored pairs")
	}
}

func TestComparisonCountsDistinctRecordingsAndUnknowns(t *testing.T) {
	d := t.TempDir()
	b, c, o := filepath.Join(d, "b"), filepath.Join(d, "c"), filepath.Join(d, "o")
	base := compareFixture(t, "replay", "pass")
	base.Results = base.Results[:2]
	base.Trials = 2
	base.Results[0].Split = "held_out"
	base.Results[1].Split = "held_out"
	base.Results[1].OriginalPromptSHA256 = "unknown"
	second := base.Results[0]
	second.Trial = 2
	base.Results = append(base.Results, second)
	saveCompareFixture(t, b, base)
	base.Results[0].Status = "fail"
	base.Results[0].Telemetry = comparisonTelemetry{Calls: 1, Usage: []map[string]int{{"input_tokens": 10, "output_tokens": 3}}}
	saveCompareFixture(t, c, base)
	if err := compareReports(b, c, o); err != nil {
		t.Fatal(err)
	}
	raw, err := readPrivate(o)
	if err != nil {
		t.Fatal(err)
	}
	var a comparisonAggregate
	if err := json.Unmarshal(raw, &a); err != nil {
		t.Fatal(err)
	}
	h := a.HeldOut
	if h.ComparableRecordings != 1 || h.UnscoredCoverage != 2 || h.Regressions != 1 || h.ComparablePasses != 1 || h.InputTokens != 10 || h.OutputTokens != 3 {
		t.Fatalf("counts = %+v", h)
	}
}

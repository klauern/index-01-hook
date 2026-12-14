package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

type comparisonRoute struct {
	Title     string `json:"title"`
	Kind      string `json:"kind"`
	ProjectID string `json:"project_id"`
}
type comparisonTelemetry struct {
	Calls int              `json:"calls"`
	Usage []map[string]int `json:"usage"`
}
type comparisonReport struct {
	Trials          int                `json:"trials"`
	FormatVersion   int                `json:"format_version"`
	FixtureVersion  int                `json:"fixture_version"`
	Mode            string             `json:"mode"`
	CorpusSHA256    string             `json:"corpus_sha256"`
	GenerationCalls int                `json:"generation_calls"`
	JudgeCalls      int                `json:"judge_calls"`
	Results         []comparisonResult `json:"results"`
}
type comparisonResult struct {
	ID                     string              `json:"id"`
	Split                  string              `json:"split"`
	InputProvenance        string              `json:"input_provenance"`
	Trial                  int                 `json:"trial"`
	OriginalModel          string              `json:"original_model"`
	OriginalPromptSHA256   string              `json:"original_prompt_sha256"`
	EvaluationModel        string              `json:"evaluation_model,omitempty"`
	EvaluationPromptSHA256 string              `json:"evaluation_prompt_sha256,omitempty"`
	Status                 string              `json:"status"`
	Observed               []comparisonRoute   `json:"observed_routes,omitempty"`
	Telemetry              comparisonTelemetry `json:"telemetry"`
}
type reportDigest struct {
	Baseline  string `json:"baseline"`
	Candidate string `json:"candidate"`
}
type comparisonCounts struct {
	ComparableTrials          int  `json:"comparable_trials"`
	Wins                      int  `json:"wins"`
	RoutingWins               int  `json:"routing_wins"`
	Regressions               int  `json:"regressions"`
	BothFail                  int  `json:"both_fail"`
	ComparablePasses          int  `json:"comparable_passes"`
	ComparableRecordings      int  `json:"comparable_recordings"`
	UnscoredCoverage          int  `json:"unscored_coverage"`
	RoutingChanges            int  `json:"routing_changes"`
	StrictItemIdentityChanges int  `json:"strict_item_identity_changes"`
	ModelCalls                int  `json:"model_calls"`
	InputTokens               int  `json:"input_tokens"`
	OutputTokens              int  `json:"output_tokens"`
	TokenUsageAvailable       bool `json:"token_usage_available"`
}
type comparisonAggregate struct {
	BaselineMode   string           `json:"baseline_mode"`
	CandidateMode  string           `json:"candidate_mode"`
	Trials         int              `json:"trials"`
	Schema         string           `json:"schema"`
	Reports        reportDigest     `json:"report_digests"`
	CorpusSHA256   string           `json:"corpus_sha256"`
	HeldOut        comparisonCounts `json:"held_out"`
	Development    comparisonCounts `json:"development"`
	HumanJudgments string           `json:"human_judgments"`
}
type pairKey struct {
	id, split string
	trial     int
}

// compareReports compares two existing local feedback reports. It never runs a model or accesses a provider.
func compareReports(baseline, candidate, out string) error {
	load := func(path string) (comparisonReport, []byte, error) {
		data, err := readPrivate(path)
		if err != nil {
			return comparisonReport{}, nil, err
		}
		var r comparisonReport
		d := json.NewDecoder(bytes.NewReader(data))
		if d.Decode(&r) != nil || d.Decode(new(any)) != io.EOF || r.FormatVersion != 2 || !validSHA256(r.CorpusSHA256) || r.Results == nil || (r.Mode != "replay" && r.Mode != "live") {
			return comparisonReport{}, nil, errors.New("invalid feedback report")
		}
		return r, data, nil
	}
	b, bd, err := load(baseline)
	if err != nil {
		return err
	}
	c, cd, err := load(candidate)
	if err != nil {
		return err
	}
	if b.CorpusSHA256 != c.CorpusSHA256 {
		return errors.New("feedback reports use different corpus digests")
	}
	if b.Trials < 1 || b.Trials > 10 || b.Trials != c.Trials {
		return errors.New("reports need matching trial counts")
	}
	agg := comparisonAggregate{Schema: "feedback-comparison-v1", Reports: reportDigest{hashBytes(bd), hashBytes(cd)}, CorpusSHA256: b.CorpusSHA256, HumanJudgments: "not measured"}
	agg.BaselineMode, agg.CandidateMode, agg.Trials = b.Mode, c.Mode, b.Trials
	splits := map[string]string{}
	pairs := map[pairKey][2]*comparisonResult{}
	for side, r := range []comparisonReport{b, c} {
		if r.GenerationCalls < 0 || r.JudgeCalls < 0 {
			return errors.New("negative call count")
		}
		for i := range r.Results {
			x := &r.Results[i]
			if x.ID == "" || (x.Split != "development" && x.Split != "held_out") || x.Trial < 1 || x.Trial > r.Trials || x.Telemetry.Calls < 0 {
				return errors.New("malformed feedback result")
			}
			if split := splits[x.ID]; split != "" && split != x.Split {
				return errors.New("case split changed")
			}
			splits[x.ID] = x.Split
			switch x.Status {
			case "pass", "fail", "error", "unsupported", "skip":
			default:
				return errors.New("invalid feedback status")
			}
			k := pairKey{x.ID, x.Split, x.Trial}
			p := pairs[k]
			if p[side] != nil {
				return errors.New("duplicate feedback result")
			}
			p[side] = x
			pairs[k] = p
		}
	}
	for id, split := range splits {
		for trial := 1; trial <= b.Trials; trial++ {
			k := pairKey{id, split, trial}
			if _, ok := pairs[k]; !ok {
				pairs[k] = [2]*comparisonResult{}
			}
		}
	}
	incompleteUsage := map[string]bool{}
	seen := map[string]bool{}
	for k, p := range pairs {
		dst := &agg.Development
		if k.split == "held_out" {
			dst = &agg.HeldOut
		}
		y, x := p[0], p[1]
		if x != nil {
			dst.ModelCalls += x.Telemetry.Calls
			if x.Telemetry.Calls != len(x.Telemetry.Usage) {
				incompleteUsage[k.split] = true
			}
			for _, usage := range x.Telemetry.Usage {
				in, a := usage["input_tokens"]
				if !a {
					in, a = usage["prompt_tokens"]
				}
				out, b := usage["output_tokens"]
				if !b {
					out, b = usage["completion_tokens"]
				}
				if in < 0 || out < 0 {
					return errors.New("invalid token usage")
				}
				if !a || !b {
					incompleteUsage[k.split] = true
				}
				dst.InputTokens += in
				dst.OutputTokens += out
			}
		}
		if !scorable(y, b.Mode) || !scorable(x, c.Mode) || x.InputProvenance != y.InputProvenance || x.OriginalModel != y.OriginalModel || x.OriginalPromptSHA256 != y.OriginalPromptSHA256 {
			dst.UnscoredCoverage++
			continue
		}
		dst.ComparableTrials++
		if !seen[k.id] {
			dst.ComparableRecordings++
			seen[k.id] = true
		}
		switch {
		case y.Status == "fail" && x.Status == "pass":
			dst.Wins++
		case y.Status == "pass" && x.Status == "fail":
			dst.Regressions++
		case x.Status == "fail":
			dst.BothFail++
		default:
			dst.ComparablePasses++
		}
		if !sameItems(x.Observed, y.Observed) {
			dst.StrictItemIdentityChanges++
		} else if !sameRoutes(x.Observed, y.Observed) {
			dst.RoutingChanges++
			if y.Status == "fail" && x.Status == "pass" {
				dst.RoutingWins++
			}
		}
	}
	agg.HeldOut.TokenUsageAvailable = agg.HeldOut.ModelCalls > 0 && !incompleteUsage["held_out"]
	agg.Development.TokenUsageAvailable = agg.Development.ModelCalls > 0 && !incompleteUsage["development"]
	if len(seen) == 0 {
		return errors.New("no scored pairs")
	}
	return writePrivate(out, agg)
}
func validSHA256(s string) bool {
	b, e := hex.DecodeString(s)
	return e == nil && len(b) == sha256.Size && len(s) == 64
}
func hashBytes(b []byte) string { h := sha256.Sum256(b); return fmt.Sprintf("%x", h) }
func scorable(x *comparisonResult, mode string) bool {
	if x == nil || (x.Status != "pass" && x.Status != "fail") || (x.InputProvenance != "original" && x.InputProvenance != "synthetic") {
		return false
	}
	if x.OriginalModel == "" || x.OriginalModel == "unknown" || !validSHA256(x.OriginalPromptSHA256) {
		return false
	}
	return mode == "replay" || (x.EvaluationModel != "" && x.EvaluationModel != "unknown" && validSHA256(x.EvaluationPromptSHA256))
}

func identityKey(r comparisonRoute) string {
	return strings.ToLower(strings.Join(strings.Fields(r.Title), " ")) + "\x00" + r.Kind
}
func sameItems(a, b []comparisonRoute) bool {
	if len(a) != len(b) {
		return false
	}
	x := make([]string, len(a))
	y := make([]string, len(b))
	for i := range a {
		x[i] = identityKey(a[i])
		y[i] = identityKey(b[i])
	}
	sort.Strings(x)
	sort.Strings(y)
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}
func sameRoutes(a, b []comparisonRoute) bool {
	if !sameItems(a, b) {
		return false
	}
	x := make(map[string][]string)
	y := make(map[string][]string)
	for _, r := range a {
		x[identityKey(r)] = append(x[identityKey(r)], r.ProjectID)
	}
	for _, r := range b {
		y[identityKey(r)] = append(y[identityKey(r)], r.ProjectID)
	}
	for k := range x {
		sort.Strings(x[k])
		sort.Strings(y[k])
		if len(x[k]) != len(y[k]) {
			return false
		}
		for i := range x[k] {
			if x[k][i] != y[k][i] {
				return false
			}
		}
	}
	return true
}

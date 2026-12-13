package main

import (
	"encoding/json"
	"github.com/klauern/index-01-hook/internal/evalcorpus"
)

// Drafts are fixed text. Never interpolate a transcript, task, project or case key.
type proposal struct {
	ID         string `json:"id"`
	Category   string `json:"category"`
	Title      string `json:"title"`
	Behavior   string `json:"intended_behavior"`
	Regression string `json:"regression_check"`
	Measure    string `json:"success_measure"`
	Recordings int    `json:"recordings"`
}
type proposalReport struct {
	Schema       string     `json:"schema"`
	CorpusSHA256 string     `json:"corpus_sha256"`
	Development  int        `json:"development"`
	Eligible     int        `json:"eligible"`
	Skipped      int        `json:"skipped"`
	Uncertain    int        `json:"uncertain"`
	Inferred     int        `json:"inferred_only_moves"`
	Explicit     int        `json:"explicit_corrections"`
	Drafts       []proposal `json:"drafts"`
}

var behaviors = []struct{ category, behavior string }{
	{"route", "Use the owner-confirmed destination for the reviewed request."},
	{"title", "Preserve the requested meaning in the title without adding details."},
	{"date", "Resolve the requested date against the recorded clock and time zone."},
	{"missing", "Include each requested item supported by the original input."},
	{"extra", "Remove items that the original input does not support."},
	{"action", "Select the owner-confirmed action without an unintended side effect."},
}

// Each recording contributes at most once per category. Counts can overlap.
func (s *session) proposals() (proposalReport, error) {
	c, err := s.reviewed()
	if err != nil {
		return proposalReport{}, err
	}
	data, err := json.Marshal(c)
	if err != nil {
		return proposalReport{}, err
	}
	report := proposalReport{Schema: "feedback-proposals-v1", CorpusSHA256: hashBytes(append(data, '\n')), Drafts: []proposal{}}
	counts := map[string]int{}
	for i, e := range s.source.Examples {
		if e.Split != "development" {
			continue
		}
		report.Development++
		eligible := len(evalcorpus.Eligibility(c, c.Examples[i])) == 0
		if eligible {
			report.Eligible++
		}
		flags := map[string]bool{}
		inferred, skipped, uncertain := false, false, !eligible
		for _, t := range e.Targets {
			key := evalcorpus.ReviewKey(e, t)
			route, reviewed := s.reviews.Active(key, "route")
			if !reviewed && t.Label.Status == "inferred" {
				inferred = true
				uncertain = true
			}
			if reviewed && route.Decision == "approve" && t.Label.Status == "inferred" {
				flags["route"] = true
			}
			for _, b := range behaviors {
				rev, ok := s.reviews.Active(key, b.category)
				if !ok {
					continue
				}
				switch rev.Decision {
				case "skip":
					skipped = true
					uncertain = true
				case "reject":
					uncertain = true
				case "correct":
					flags[b.category] = true
				}
			}
		}
		if skipped {
			report.Skipped++
		}
		if eligible && inferred {
			report.Inferred++
		}
		if uncertain {
			report.Uncertain++
		}
		if !eligible {
			continue
		}
		if len(flags) > 0 {
			report.Explicit++
		}
		for category := range flags {
			counts[category]++
		}
	}
	for _, b := range behaviors {
		n := counts[b.category]
		if n < 2 {
			continue
		}
		report.Drafts = append(report.Drafts, proposal{ID: "feedback-" + b.category, Category: b.category, Title: "Review repeated " + b.category + " corrections", Behavior: b.behavior, Recordings: n, Regression: "Check the reviewed cases privately. Compare independent held-out cases and inspect each regression.", Measure: "Reduce owner-confirmed " + b.category + " errors without new regressions. Report coverage and unresolved cases."})
	}
	return report, nil
}

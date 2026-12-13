package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"sort"

	"github.com/klauern/index-01-hook/internal/evalcorpus"
)

type inboxItem struct {
	Key                 string              `json:"key,omitempty"`
	Index               int                 `json:"item_index"`
	Original            string              `json:"original"`
	Extracted           json.RawMessage     `json:"extracted"`
	OriginalDestination string              `json:"original_destination"`
	ObservedDestination string              `json:"observed_destination"`
	LabelSource         string              `json:"label_source"`
	Corrections         []evalcorpus.Review `json:"corrections"`
	DecisionTemplate    decisionInput       `json:"decision_template"`
	ExtractionStatus    string              `json:"extraction_status,omitempty"`
}
type inboxCard struct {
	Transcript     string      `json:"transcript,omitempty"`
	NextIncomplete string      `json:"next_incomplete,omitempty"`
	Blockers       []string    `json:"blockers,omitempty"`
	Status         string      `json:"status"`
	Fingerprint    string      `json:"recording_fingerprint,omitempty"`
	RouteOptions   []string    `json:"route_options"`
	Items          []inboxItem `json:"items"`
}

// inbox writes one private recording card. Focus accepts an exact target key or recording fingerprint.
func (s *session) inbox(out, focus string) error {
	var selected *evalcorpus.Example
	if focus != "" {
		for i := range s.source.Examples {
			e := &s.source.Examples[i]
			if e.Split == "development" && (e.RecordingFingerprint == focus || hasReviewKey(*e, focus)) {
				selected = e
				break
			}
		}
		if selected == nil {
			if _, ok := s.records[focus]; ok && !heldOut(focus) {
				return s.archiveCard(out, focus)
			}
			return errors.New("focus does not match a development recording or target")
		}
	} else {
		for i := range s.source.Examples {
			e := &s.source.Examples[i]
			if e.Split != "development" {
				continue
			}
			for _, t := range e.Targets {
				key := evalcorpus.ReviewKey(*e, t)
				if routeEditable(t) {
					if _, active := s.reviews.Active(key, "route"); !active {
						selected = e
						break
					}
				}
			}
			if selected != nil {
				break
			}
		}
		if selected == nil {
			fps := make([]string, 0, len(s.records))
			for fp := range s.records {
				if _, ok := exampleFingerprint(s.source, fp); !ok && !heldOut(fp) {
					fps = append(fps, fp)
				}
			}
			sort.Strings(fps)
			if len(fps) > 0 {
				return s.archiveCard(out, fps[0])
			}
			return writePrivate(out, inboxCard{Status: "complete", RouteOptions: []string{}, Items: []inboxItem{}})
		}
	}
	card := inboxCard{Status: "recording", Fingerprint: selected.RecordingFingerprint, RouteOptions: routeOptions(*selected), Items: []inboxItem{}}
	card.Blockers = evalcorpus.Eligibility(s.source, *selected)
	r, has := s.records[selected.RecordingFingerprint]
	for _, t := range selected.Targets {
		key := evalcorpus.ReviewKey(*selected, t)
		if !routeEditable(t) {
			continue
		}
		if focus == "" {
			if _, active := s.reviews.Active(key, "route"); active {
				continue
			}
		}
		extracted := json.RawMessage("null")
		originalProject := ""
		if has {
			for _, d := range r.Deliveries {
				if d.Index == t.ItemIndex {
					originalProject = d.Project
					break
				}
			}
			if r.Extraction != nil && t.ItemIndex >= 0 && t.ItemIndex < len(r.Extraction.Items) {
				extracted = r.Extraction.Items[t.ItemIndex]
			}
		}
		revs := []evalcorpus.Review{}
		for _, rev := range s.reviews {
			if rev.Key == key {
				revs = append(revs, rev)
			}
		}
		revision := 0
		if latest, ok := s.reviews.Latest(key); ok {
			revision = latest.Revision
		}
		card.Items = append(card.Items, inboxItem{Key: key, Index: t.ItemIndex, Original: selected.Input.Text, Extracted: extracted, OriginalDestination: originalProject, ObservedDestination: t.ObservedProjectID, LabelSource: t.Label.Basis, Corrections: revs, DecisionTemplate: decisionInput{Key: key, Revision: &revision, Decision: "", Category: "route"}, ExtractionStatus: extractionStatus(r, has, t.ItemIndex)})
	}
	if focus != "" { // Keep the focused item first, then show its recording siblings.
		sort.SliceStable(card.Items, func(i, j int) bool { return card.Items[i].Key == focus && card.Items[j].Key != focus })
	}
	return writePrivate(out, card)
}
func extractionStatus(r recording, has bool, index int) string {
	if !has || r.Extraction == nil {
		return "missing"
	}
	if index < 0 || len(r.Extraction.Items) > 0 && index >= len(r.Extraction.Items) {
		return "missing_item"
	}
	if len(r.Extraction.Items) == 0 {
		return "empty"
	}
	return "present"
}
func routeEditable(t evalcorpus.Target) bool {
	return t.Label.Status != "approved" && t.Label.Status != "blocked"
}
func hasReviewKey(e evalcorpus.Example, key string) bool {
	for _, t := range e.Targets {
		if evalcorpus.ReviewKey(e, t) == key {
			return true
		}
	}
	return false
}
func heldOut(fp string) bool { h := sha256.Sum256([]byte(fp)); return int(h[0])%5 == 0 }
func (s *session) archiveCard(out, fp string) error {
	r := s.records[fp]
	card := inboxCard{Status: "recording", Fingerprint: fp, RouteOptions: []string{}, Items: []inboxItem{}}
	card.Transcript = r.Transcript
	for other := range s.records {
		if other > fp && !heldOut(other) && (card.NextIncomplete == "" || other < card.NextIncomplete) {
			if _, imported := exampleFingerprint(s.source, other); !imported {
				card.NextIncomplete = other
			}
		}
	}
	if r.Extraction == nil {
		card.Status = "missing_extraction"
	} else if len(r.Extraction.Items) == 0 {
		card.Status = "empty_extraction"
	} else {
		card.Status = "recording"
		for i, raw := range r.Extraction.Items {
			observed, original := "", ""
			for _, d := range r.Deliveries {
				if d.Index == i {
					original = d.Project
					observed = d.Project
					if d.Observation != nil && d.Observation.Project != "" {
						observed = d.Observation.Project
					}
					break
				}
			}
			card.Items = append(card.Items, inboxItem{Index: i, Original: r.Transcript, Extracted: raw, OriginalDestination: original, ObservedDestination: observed, Corrections: []evalcorpus.Review{}, DecisionTemplate: decisionInput{Revision: intPtr(0), Decision: "", Category: "route"}, ExtractionStatus: "present"})
		}
	}
	return writePrivate(out, card)
}
func intPtr(v int) *int { return &v }
func exampleFingerprint(c evalcorpus.Corpus, fp string) (evalcorpus.Example, bool) {
	for _, e := range c.Examples {
		if e.RecordingFingerprint == fp {
			return e, true
		}
	}
	return evalcorpus.Example{}, false
}
func routeOptions(e evalcorpus.Example) []string {
	r := e.Routing
	if r == nil {
		return []string{}
	}
	out := []string{}
	if r.DefaultProjectID != "" {
		out = append(out, r.DefaultProjectID)
	}
	if r.NoteProjectID != "" {
		out = append(out, r.NoteProjectID)
	}
	for _, v := range r.Aliases {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

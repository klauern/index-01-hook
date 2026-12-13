package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/klauern/index-01-hook/internal/evalcorpus"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, time.Now().UTC()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer, now time.Time) error {
	opts := flag.NewFlagSet("eval-review", flag.ContinueOnError)
	opts.SetOutput(io.Discard)
	input := opts.String("input", "", "private evaluation export")
	journal := opts.String("journal", "", "previous private journal")
	action := opts.String("action", "summary", "offline operation")
	decision := opts.String("decision", "", "private decision file")
	out := opts.String("out", "", "new private output file")
	focus := opts.String("focus", "", "private review key to revisit")
	candidate := opts.String("candidate", "", "candidate report to compare with input")
	choice := opts.String("choice", "", "explicit decision for an inbox card")
	item := opts.Int("item", 1, "one-based card position")
	category := opts.String("category", "route", "feedback category")
	option := opts.Int("option", 0, "one-based destination for a route correction")
	change := opts.String("change", "", "private change artifact for the owner decision")
	if opts.Parse(args) != nil || opts.NArg() != 0 || *input == "" || (*action == "decide" || *action == "gate") != (*decision != "") || (*action == "summary") != (*out == "") || (*action == "gate") != (*change != "") {
		return errors.New("use -input EXPORT [-journal JOURNAL] [-action ACTION -out NEW_FILE] [-decision FILE]")
	}
	if (*choice != "" && *action != "decide") || (*choice == "" && (*item != 1 || *category != "route" || *option != 0)) {
		return errors.New("card options require decide and an explicit choice")
	}
	if *focus != "" && *action != "next" {
		return errors.New("focus requires next")
	}
	if *action == "gate" {
		if *journal != "" || *candidate == "" {
			return errors.New("gate requires proposals, comparison, change and decision")
		}
		artifact, err := readPrivate(*change)
		if err != nil || len(artifact) == 0 {
			return errors.New("missing private change artifact")
		}

		if len(bytes.TrimSpace(artifact)) == 0 {
			return errors.New("change does not match owner decision")
		}
		return gate(*input, *candidate, *decision, *out, hashBytes(artifact), now)
	}
	if *action == "compare" {
		if *candidate == "" || *journal != "" {
			return errors.New("compare requires a baseline and candidate report only")
		}
		return compareReports(*input, *candidate, *out)
	}
	if *candidate != "" {
		return errors.New("candidate requires compare")
	}
	s, err := openSession(*input, *journal, now)
	if err != nil {
		return err
	}
	corpus, err := s.reviewed()
	if err != nil {
		return err
	}
	switch *action {
	case "next":
		return s.inbox(*out, *focus)
	case "prepare":
		if err := os.Mkdir(*out, 0700); err != nil {
			return errors.New("choose a new private batch directory")
		}
		if len(corpus.Examples) > 0 {
			if err := writePrivate(filepath.Join(*out, "corpus.json"), corpus); err != nil {
				return err
			}
		}
		drafts, err := s.proposals()
		if err != nil {
			return err
		}
		if err := writePrivate(filepath.Join(*out, "proposals.json"), drafts); err != nil {
			return err
		}
		if err := s.inbox(filepath.Join(*out, "next.json"), ""); err != nil {
			return err
		}
		fallthrough
	case "summary":
		counts := evalcorpus.SummarizeCoverage(corpus)
		return json.NewEncoder(stdout).Encode(map[string]int{"recordings": len(s.records), "imported": counts.Recordings, "eligible": counts.Ready, "replay_ready": counts.ReplayReady, "unlabeled": counts.LabelStatus["unlabeled"], "inferred": counts.LabelStatus["inferred"], "approved": counts.LabelStatus["approved"], "stale_revisions": s.stale, "expired_revisions": s.expired})
	case "corpus":
		if len(corpus.Examples) == 0 {
			return errors.New("no imported examples")
		}
		return writePrivate(*out, corpus)
	case "refresh":
		if *journal == "" {
			return errors.New("refresh requires a prior journal")
		}
		if s.reviews == nil {
			s.reviews = evalcorpus.Reviews{}
		}
		return writePrivate(*out, s.reviews)
	case "decide":
		if s.stale+s.expired > 0 {
			return errors.New("review summary and refresh the journal before deciding")
		}
		data, err := readPrivate(*decision)
		if err != nil {
			return err
		}
		if *choice != "" {
			data, err = cardDecision(data, *choice, *category, *item, *option)
			if err != nil {
				return err
			}
		}
		return s.decide(data, *out)
	default:
		return errors.New("unknown review action")
	}
}

type decisionInput struct {
	Key       string `json:"key"`
	Revision  *int   `json:"revision"`
	Decision  string `json:"decision"`
	Category  string `json:"category"`
	ProjectID string `json:"project_id,omitempty"`
}

func cardDecision(data []byte, choice, category string, item, option int) ([]byte, error) {
	var card inboxCard
	if json.Unmarshal(data, &card) != nil || item < 1 || item > len(card.Items) {
		return nil, errors.New("select an item from a review card")
	}
	target := card.Items[item-1]
	d := target.DecisionTemplate
	if target.Key == "" || target.Key != d.Key || d.Revision == nil {
		return nil, errors.New("no reviewable delivery")
	}
	d.Decision, d.Category, d.ProjectID = choice, category, ""
	if choice == "correct" && category == "route" {
		if option < 1 || option > len(card.RouteOptions) {
			return nil, errors.New("select a destination by number")
		}
		d.ProjectID = card.RouteOptions[option-1]
	} else if option != 0 {
		return nil, errors.New("only a routing correction takes a destination")
	}
	return json.Marshal(d)
}

func (s *session) decide(data []byte, out string) error {
	var d decisionInput
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&d) != nil || d.Revision == nil || dec.Decode(new(any)) != io.EOF {
		return errors.New("invalid decision file")
	}
	for _, e := range s.source.Examples {
		if e.Split != "development" {
			continue
		}
		for _, t := range e.Targets {
			if evalcorpus.ReviewKey(e, t) != d.Key {
				continue
			}
			if d.Category == "route" && (t.Label.Status == "approved" || t.Label.Status == "blocked") {
				return errors.New("cannot replace an explicit source review")
			}
			latest, _ := s.reviews.Latest(d.Key)
			if latest.Revision != *d.Revision {
				return errors.New("stale review revision")
			}
			next, err := s.reviews.Decide(e, t, d.Decision, d.Category, d.ProjectID, s.now, s.records[e.RecordingFingerprint].ExpiresAt)
			if err != nil {
				return err
			}
			if _, err = next.Apply(s.source, s.now); err != nil {
				return err
			}
			return writePrivate(out, next)
		}
	}
	return errors.New("decision does not match the current evidence")
}

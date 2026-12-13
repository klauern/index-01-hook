// Command eval-review works only on local, owner-approved evaluation exports.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/klauern/index-01-hook/internal/evalcorpus"
)

type recording struct {
	Fingerprint string                                    `json:"recording_fingerprint"`
	Transcript  string                                    `json:"transcript"`
	ExpiresAt   time.Time                                 `json:"expires_at"`
	Extraction  *struct{ Items, Tasks []json.RawMessage } `json:"extraction"`
	Deliveries  []struct {
		Index       int    `json:"item_index"`
		Task        string `json:"task_id"`
		Project     string `json:"project_id"`
		Observation *struct {
			Project string `json:"project_id"`
			Status  string `json:"status"`
		} `json:"observation"`
		Title string `json:"title"`
	} `json:"deliveries"`
}

type session struct {
	source         evalcorpus.Corpus
	records        map[string]recording
	reviews        evalcorpus.Reviews
	stale, expired int
	now            time.Time
}

func readPrivate(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("expected a private regular file (mode 0600)")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("cannot read private input")
	}
	return data, nil
}

// Never replace an export, a journal or an earlier comparison.
func writePrivate(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return errors.New("cannot encode private output")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("choose a new private output path")
	}
	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		if os.Remove(path) != nil {
			return errors.New("remove incomplete private output")
		}
		return errors.New("cannot save private output")
	}
	return nil
}

func openSession(input, journal string, now time.Time) (*session, error) {
	data, err := readPrivate(input)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Archive      json.RawMessage   `json:"evidence_archive"`
		Digest       string            `json:"latest_snapshot_digest"`
		Collected    time.Time         `json:"collected_at"`
		Observations []json.RawMessage `json:"observations"`
		Type         string            `json:"type"`
	}
	var compact bytes.Buffer
	var archive []recording
	if json.Unmarshal(data, &envelope) != nil || envelope.Type != "routing_feedback_ledger" || envelope.Collected.IsZero() || envelope.Collected.After(now) || json.Compact(&compact, envelope.Archive) != nil || fmt.Sprintf("%x", sha256.Sum256(compact.Bytes())) != envelope.Digest || json.Unmarshal(envelope.Archive, &archive) != nil || archive == nil {
		return nil, errors.New("expected an intact evaluation export")
	}
	s := &session{records: map[string]recording{}, now: now}
	sameProject := func(project, observed string) bool {
		return project == observed || (observed == "inbox" && strings.HasPrefix(project, "inbox") && strings.Trim(strings.TrimPrefix(project, "inbox"), "0123456789") == "")
	}
	for _, r := range archive {
		if !now.Before(r.ExpiresAt) {
			return nil, errors.New("expired evidence: delete the old export and use a fresh one")
		}
		if _, ok := s.records[r.Fingerprint]; ok || r.Fingerprint == "" {
			return nil, errors.New("ambiguous recording identity")
		}
		s.records[r.Fingerprint] = r
	}
	if len(envelope.Observations) > 0 {
		s.source, err = evalcorpus.Import(data)
		if err != nil {
			return nil, errors.New("invalid routing evidence")
		}
	}
	keys := map[string]time.Time{}
	for _, e := range s.source.Examples {
		r, ok := s.records[e.RecordingFingerprint]
		if !ok || r.Transcript != e.Input.Text || len(r.Deliveries) != len(e.Targets) {
			return nil, errors.New("recording does not match export")
		}
		indices := make(map[int]bool)
		for _, d := range r.Deliveries {
			if indices[d.Index] {
				return nil, errors.New("duplicate delivery index")
			}
			indices[d.Index] = true
		}
		for _, t := range e.Targets {
			matched := false
			for _, d := range r.Deliveries {
				if d.Index == t.ItemIndex && d.Task == t.TaskID && d.Title == t.Title {
					project := d.Project
					if d.Observation != nil && d.Observation.Status == "verified" && len(e.Blockers) == 0 {
						project = d.Observation.Project
					}
					matched = sameProject(project, t.ObservedProjectID) || len(e.Blockers) > 0 && d.Observation != nil && sameProject(d.Observation.Project, t.ObservedProjectID)
				}
			}
			if !matched {
				return nil, errors.New("delivery does not match export")
			}
			keys[evalcorpus.ReviewKey(e, t)] = r.ExpiresAt
		}
	}
	if journal != "" {
		raw, err := readPrivate(journal)
		if err != nil {
			return nil, err
		}
		var entries evalcorpus.Reviews
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if dec.Decode(&entries) != nil || entries == nil || dec.Decode(new(any)) != io.EOF {
			return nil, errors.New("invalid review journal")
		}
		for _, entry := range entries {
			expiry, ok := keys[entry.Key]
			switch {
			case !now.Before(entry.ExpiresAt):
				s.expired++
			case !ok || !entry.ExpiresAt.Equal(expiry):
				s.stale++
			default:
				s.reviews = append(s.reviews, entry)
			}
		}
	}
	if _, err := s.reviewed(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *session) reviewed() (evalcorpus.Corpus, error) {
	if len(s.source.Examples) == 0 {
		return s.source, nil
	}
	return s.reviews.Apply(s.source, s.now)
}

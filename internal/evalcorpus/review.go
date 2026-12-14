package evalcorpus

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// Review is one immutable decision in the review journal.
type Review struct {
	Key       string    `json:"key"`
	Revision  int       `json:"revision"`
	At        time.Time `json:"at"`
	ExpiresAt time.Time `json:"expires_at"`
	Decision  string    `json:"decision"`
	Category  string    `json:"category"`
	ProjectID string    `json:"project_id"`
}

type Reviews []Review

var reviewKeyPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ReviewKey identifies stable recording and target evidence. Collection timestamps are excluded.
func ReviewKey(e Example, t Target) string {
	identity := struct {
		Fingerprint string          `json:"fingerprint"`
		Input       Input           `json:"input"`
		Output      json.RawMessage `json:"output"`
		Index       int             `json:"index"`
		TaskID      string          `json:"task_id"`
		Kind        string          `json:"kind"`
		Title       string          `json:"title"`
		Observed    string          `json:"observed"`
		Label       Label           `json:"label"`
		Split       string          `json:"split"`
	}{e.RecordingFingerprint, e.Input, e.SavedOutput, t.ItemIndex, t.TaskID, t.Kind, t.Title, t.ObservedProjectID, t.Label, e.Split}
	data, _ := json.Marshal(identity)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (r Reviews) Latest(key string) (Review, bool) {
	var latest Review
	found := false
	for _, item := range r {
		if item.Key == key && (!found || item.Revision > latest.Revision) {
			latest = item
			found = true
		}
	}
	return latest, found
}

// Active returns the latest decision that has not been undone for this key and category.
func (r Reviews) Active(key, category string) (Review, bool) {
	var active Review
	found := false
	for _, item := range r {
		if item.Key != key || item.Category != category {
			continue
		}
		if item.Decision == "undo" {
			found = false
			continue
		}
		active = item
		found = true
	}
	return active, found
}

func (r Reviews) Decide(e Example, t Target, decision, category, project string, now, expiry time.Time) (Reviews, error) {
	if now.IsZero() || expiry.IsZero() {
		return nil, errors.New("review time and expiry are required")
	}
	if err := validateDecisionFields(decision, category, project); err != nil {
		return nil, err
	}
	if !expiry.After(now) {
		return nil, errors.New("review expiry must follow decision time")
	}
	if err := validateJournal(r); err != nil {
		return nil, err
	}
	key := ReviewKey(e, t)
	previous, exists := r.Latest(key)
	if exists && (!now.After(previous.At) || expiry.After(previous.ExpiresAt)) {
		return nil, errors.New("review time must advance and expiry cannot extend")
	}
	if decision == "undo" {
		if _, ok := r.Active(key, category); !ok {
			return nil, errors.New("no active review to undo")
		}
	}
	entry := Review{Key: key, Revision: 1, At: now, ExpiresAt: expiry, Decision: decision, Category: category, ProjectID: project}
	if exists {
		entry.Revision = previous.Revision + 1
	}
	return append(append(Reviews(nil), r...), entry), nil
}

func validateDecisionFields(decision, category, project string) error {
	if !validCategory(category) {
		return errors.New("invalid review category")
	}
	switch decision {
	case "approve", "correct", "reject", "skip", "undo":
	default:
		return errors.New("invalid review decision")
	}
	if decision == "correct" && category == "route" {
		if !validID(project) {
			return errors.New("route correction requires a project ID")
		}
	} else if project != "" {
		return errors.New("project ID is only valid for a route correction")
	}
	return nil
}
func validCategory(c string) bool {
	switch c {
	case "route", "title", "date", "missing", "extra", "action":
		return true
	}
	return false
}

func validateJournal(r Reviews) error {
	last := map[string]Review{}
	active := map[string]map[string]bool{}
	for _, x := range r {
		if !reviewKeyPattern.MatchString(x.Key) || x.Revision < 1 || x.At.IsZero() || x.ExpiresAt.IsZero() || !x.ExpiresAt.After(x.At) {
			return errors.New("invalid review journal entry")
		}
		if err := validateDecisionFields(x.Decision, x.Category, x.ProjectID); err != nil {
			return errors.New("invalid review journal entry")
		}
		p, ok := last[x.Key]
		if (!ok && x.Revision != 1) || (ok && (x.Revision != p.Revision+1 || !x.At.After(p.At) || x.ExpiresAt.After(p.ExpiresAt))) {
			return errors.New("invalid review revision chain")
		}
		if active[x.Key] == nil {
			active[x.Key] = map[string]bool{}
		}
		if x.Decision == "undo" {
			if !active[x.Key][x.Category] {
				return errors.New("undo has no active decision in category")
			}
			active[x.Key][x.Category] = false
		} else {
			active[x.Key][x.Category] = true
		}
		last[x.Key] = x
	}
	return nil
}

// Apply returns a copied corpus with active route decisions applied.
func (r Reviews) Apply(c Corpus, now time.Time) (Corpus, error) {
	if now.IsZero() {
		return Corpus{}, errors.New("application time is required")
	}
	if err := Validate(c); err != nil {
		return Corpus{}, fmt.Errorf("invalid corpus: %w", err)
	}
	if err := validateJournal(r); err != nil {
		return Corpus{}, err
	}
	out, err := cloneCorpus(c)
	if err != nil {
		return Corpus{}, err
	}
	byKey := map[string][]*Target{}
	examples := map[string]*Example{}
	for i := range out.Examples {
		e := &out.Examples[i]
		for j := range e.Targets {
			t := &e.Targets[j]
			key := ReviewKey(*e, *t)
			byKey[key] = append(byKey[key], t)
			examples[key] = e
		}
	}
	active := map[string]map[string]Review{}
	for _, x := range r {
		if x.At.After(now) {
			return Corpus{}, errors.New("review is from the future")
		}
		if active[x.Key] == nil {
			active[x.Key] = map[string]Review{}
		}
		if !now.Before(x.ExpiresAt) {
			delete(active[x.Key], x.Category)
			continue
		}
		if x.Decision == "undo" {
			delete(active[x.Key], x.Category)
		} else {
			active[x.Key][x.Category] = x
		}
	}
	for key, categories := range active {
		if len(categories) == 0 {
			continue
		}
		matches := byKey[key]
		if len(matches) == 0 {
			return Corpus{}, errors.New("active review does not match corpus evidence")
		}
		if len(matches) > 1 {
			return Corpus{}, errors.New("active review matches ambiguous corpus evidence")
		}
	}
	for key, categories := range active {
		x, ok := categories["route"]
		if !ok {
			continue
		}
		t := byKey[key][0]
		e := examples[key]
		if sourceReviewLabel(t.Label) {
			continue
		}
		if (x.Decision == "approve" || x.Decision == "correct") && len(e.Blockers) > 0 {
			return Corpus{}, errors.New("cannot approve target in example with blockers")
		}
		switch x.Decision {
		case "approve":
			t.Label = Label{ProjectID: t.ObservedProjectID, Status: "approved", Basis: "manual_review"}
		case "correct":
			routing := EffectiveRouting(out, *e)
			if routing == nil || !supportedProject(x.ProjectID, routing) {
				return Corpus{}, errors.New("review references unknown project")
			}
			t.Label = Label{ProjectID: x.ProjectID, Status: "approved", Basis: "manual_review"}
		case "reject":
			t.Label = Label{Status: "blocked", Basis: "manual_review_rejected"}
		case "skip":
			t.Label = Label{Status: "unlabeled", Basis: "manual_review_skipped"}
		}
	}
	return out, nil
}
func sourceReviewLabel(label Label) bool {
	return label.Status == "approved" || label.Status == "blocked" || label.Basis == "candidate_review" || label.Basis == "event_review" || label.Basis == "candidate_review_pending" || label.Basis == "candidate_review_rejected"
}
func cloneCorpus(c Corpus) (Corpus, error) {
	data, err := json.Marshal(c)
	if err != nil {
		return Corpus{}, err
	}
	var out Corpus
	if err = json.Unmarshal(data, &out); err != nil {
		return Corpus{}, err
	}
	return out, nil
}

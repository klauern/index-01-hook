package actionrunner

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const issueAttemptsSchema = `CREATE TABLE IF NOT EXISTS issue_attempts (
	sequence INTEGER PRIMARY KEY,
	dispatch_id TEXT NOT NULL UNIQUE,
	repository TEXT NOT NULL,
	issue_id TEXT NOT NULL,
	attempted_at TEXT NOT NULL,
	problem TEXT CHECK (length(problem) > 0),
	pull_request INTEGER CHECK (pull_request > 0),
	verified_head TEXT,
	CHECK ((pull_request IS NULL) = (verified_head IS NULL)),
	CHECK (problem IS NULL OR pull_request IS NULL)
)`

// Only a confirmed failure releases the issue for a new attempt.
const issueAttemptsIndex = `CREATE UNIQUE INDEX IF NOT EXISTS issue_attempts_pending_or_completed
	ON issue_attempts (repository, issue_id) WHERE problem IS NULL`

// IssueAttempt links one dispatch to an approved Beads issue, not a recurring task.
type IssueAttempt struct {
	DispatchID string
	Repository string
	IssueID    string
}

// AttemptNote is the last failure for this issue before the new dispatch.
type AttemptNote struct {
	DispatchID  string
	AttemptedAt time.Time
	Problem     string
}

// IssueResult comes from a trusted worker. Supply a reviewed problem summary,
// never raw logs, credentials, provider responses or private task content.
type IssueResult struct {
	DispatchID  string
	PullRequest int
	HeadSHA     string
	Problem     string
}

// PullRequestVerifier must verify that the open PR belongs to this exact
// repository, issue and dispatch. Its current head must equal result.HeadSHA
// and have passed validation. Concurrent duplicate results can repeat this read.
type PullRequestVerifier interface {
	VerifyOpenPullRequest(context.Context, IssueAttempt, IssueResult) error
}

var validIssueID = regexp.MustCompile(`^index-01-hook-[a-z0-9]+(\.[0-9]+)*$`)
var validHeadSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

func validIssue(repository, issueID string) bool {
	return repository == "klauern/index-01-hook" && validIssueID.MatchString(issueID)
}

func validAttemptText(s string, limit int) bool {
	return s != "" && len(s) <= limit && utf8.ValidString(s) && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0
}

// BeginIssueAttempt records a pending attempt after the caller has checked issue
// existence and authorization. It returns only the preceding failure in journal
// order, independent of clock changes. A duplicate dispatch ID cannot start work.
func (r *Runner) BeginIssueAttempt(ctx context.Context, a IssueAttempt) (*AttemptNote, error) {
	if !validIssue(a.Repository, a.IssueID) || !validAttemptText(a.DispatchID, 200) {
		return nil, errors.New("invalid issue attempt")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// The first operation takes the write lock. No other opener can finish
	// this attempt between insertion and the prior-note lookup.
	_, err = tx.ExecContext(ctx, `INSERT INTO issue_attempts(dispatch_id,repository,issue_id,attempted_at)
		VALUES(?,?,?,?)`, a.DispatchID, a.Repository, a.IssueID, r.timestamp())
	if err != nil {
		return nil, errors.New("cannot start issue attempt; check the original dispatch before submitting work")
	}
	var note AttemptNote
	var at string
	err = tx.QueryRowContext(ctx, `SELECT dispatch_id,attempted_at,problem FROM issue_attempts
		WHERE repository=? AND issue_id=? AND problem IS NOT NULL ORDER BY sequence DESC LIMIT 1`,
		a.Repository, a.IssueID).Scan(&note.DispatchID, &at, &note.Problem)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, tx.Commit()
	}
	if err != nil {
		return nil, err
	}
	note.AttemptedAt, err = time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return nil, errors.New("invalid prior attempt time")
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &note, nil
}

// ApplyIssueResult records one terminal result in the offline journal. It never
// submits work or writes to an external task system. Replaying the identical
// verified head acknowledges the recorded result, not the PR's current status.
func (r *Runner) ApplyIssueResult(ctx context.Context, result IssueResult, verifier PullRequestVerifier) error {
	success := result.PullRequest > 0 && validHeadSHA.MatchString(result.HeadSHA) && result.Problem == ""
	failure := result.PullRequest == 0 && result.HeadSHA == "" && validAttemptText(result.Problem, 1000)
	if !validAttemptText(result.DispatchID, 200) || (!success && !failure) {
		return errors.New("invalid issue result")
	}
	a := IssueAttempt{DispatchID: result.DispatchID}
	var stored IssueResult
	stored.DispatchID = a.DispatchID
	read := func() error {
		return r.db.QueryRowContext(ctx, `SELECT repository,issue_id,COALESCE(problem,''),
			COALESCE(pull_request,0),COALESCE(verified_head,'') FROM issue_attempts WHERE dispatch_id=?`,
			a.DispatchID).Scan(&a.Repository, &a.IssueID, &stored.Problem, &stored.PullRequest, &stored.HeadSHA)
	}
	if err := read(); err != nil {
		return err
	}
	if !validIssue(a.Repository, a.IssueID) {
		return errors.New("invalid stored issue binding")
	}
	if stored == result {
		return nil
	}
	if stored.PullRequest != 0 || stored.Problem != "" {
		return errors.New("conflicting issue result")
	}
	if success && (verifier == nil || verifier.VerifyOpenPullRequest(ctx, a, result) != nil) {
		return errors.New("open pull request not verified for this dispatch")
	}
	// Do not hold a transaction during verification. Only one caller can
	// move a pending attempt to a terminal state, even across processes.
	res, err := r.db.ExecContext(ctx, `UPDATE issue_attempts
		SET pull_request=NULLIF(?,0),verified_head=NULLIF(?,''),problem=NULLIF(?,'')
		WHERE dispatch_id=? AND repository=? AND issue_id=? AND problem IS NULL AND pull_request IS NULL`,
		result.PullRequest, result.HeadSHA, result.Problem, a.DispatchID, a.Repository, a.IssueID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 1 {
		return err
	}
	if err := read(); err != nil {
		return err
	}
	if stored != result {
		return errors.New("conflicting issue result")
	}
	return nil
}

// IssueCompleted reports only the journal's verified outcome, not live Beads status.
func (r *Runner) IssueCompleted(ctx context.Context, repository, issueID string) (bool, error) {
	if !validIssue(repository, issueID) {
		return false, errors.New("invalid issue binding")
	}
	var complete bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM issue_attempts
		WHERE repository=? AND issue_id=? AND pull_request IS NOT NULL)`, repository, issueID).Scan(&complete)
	return complete, err
}

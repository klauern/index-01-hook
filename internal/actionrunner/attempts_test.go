package actionrunner

import (
	"context"
	"errors"
	"testing"
	"time"
)

// The approved P1 worker contract is recorded in index-01-hook-3er. The
// issue/PR pairs are from #85 and #84. Dispatch IDs are local test keys.
func issueAttempt() IssueAttempt {
	return IssueAttempt{DispatchID: "first", Repository: "klauern/index-01-hook", IssueID: "index-01-hook-alh.1"}
}

const failureFixture = "Go 1.26.11 cannot load the module"

const head85 = "51d5ca91aeaa0cc1a8bce0e2e43345aa53a3ee79"
const head84 = "91f3b3291666cb72089f82b4a65f6c0fee937458"

type verifyPR func(context.Context, IssueAttempt, IssueResult) error

func (f verifyPR) VerifyOpenPullRequest(ctx context.Context, a IssueAttempt, result IssueResult) error {
	return f(ctx, a, result)
}

func attemptRunner(t *testing.T, path string) *Runner {
	t.Helper()
	r := openTest(t, path, &testHandler{})
	t.Cleanup(func() { closeTestRunner(t, r) })
	return r
}

func checkCompleted(t *testing.T, r *Runner, a IssueAttempt, want bool) {
	t.Helper()
	got, err := r.IssueCompleted(t.Context(), a.Repository, a.IssueID)
	if err != nil || got != want {
		t.Fatalf("completion = %v, %v; want %v", got, err, want)
	}
}

func TestIssueAttemptRequiresVerifiedPRForLinkedIssue(t *testing.T) {
	ctx := t.Context()
	path := t.TempDir() + "/attempts.db"
	a := issueAttempt()
	other := IssueAttempt{DispatchID: "other", Repository: a.Repository, IssueID: "index-01-hook-wbw.1"}
	result := IssueResult{DispatchID: a.DispatchID, PullRequest: 85, HeadSHA: head85}
	t.Run("record", func(t *testing.T) {
		r := attemptRunner(t, path)
		for _, attempt := range []IssueAttempt{a, other} {
			if note, err := r.BeginIssueAttempt(ctx, attempt); err != nil || note != nil {
				t.Fatalf("begin: note present=%v err=%v", note != nil, err)
			}
			checkCompleted(t, r, attempt, false)
		}
		calls := 0
		verify := verifyPR(func(_ context.Context, got IssueAttempt, pr IssueResult) error {
			calls++
			if got != a || pr != result {
				return errors.New("wrong dispatch or PR")
			}
			return nil
		})
		if err := r.ApplyIssueResult(ctx, result, nil); err == nil {
			t.Fatal("accepted success without a verifier")
		}
		for _, invalid := range []IssueResult{
			{DispatchID: a.DispatchID, PullRequest: 84, HeadSHA: head84},
			{DispatchID: a.DispatchID, PullRequest: 85, HeadSHA: head84},
			{DispatchID: a.DispatchID, PullRequest: 85},
			{DispatchID: a.DispatchID},
			{DispatchID: a.DispatchID, PullRequest: 85, Problem: failureFixture},
			{DispatchID: "unknown", Problem: failureFixture},
			{DispatchID: a.DispatchID, Problem: "\n"},
		} {
			if err := r.ApplyIssueResult(ctx, invalid, verify); err == nil {
				t.Fatal("accepted invalid result")
			}
		}
		checkCompleted(t, r, a, false)
		if err := r.ApplyIssueResult(ctx, result, verify); err != nil || calls != 3 {
			t.Fatalf("verified result: %v, calls=%d", err, calls)
		}
		checkCompleted(t, r, a, true)
		checkCompleted(t, r, other, false)
	})
	r := attemptRunner(t, path)
	if err := r.ApplyIssueResult(ctx, result, nil); err != nil {
		t.Fatalf("replay after reopen: %v", err)
	}
	changed := result
	changed.HeadSHA = head84
	if err := r.ApplyIssueResult(ctx, changed, nil); err == nil {
		t.Fatal("replay replaced the verified head")
	}
	if err := r.ApplyIssueResult(ctx, IssueResult{DispatchID: a.DispatchID, Problem: failureFixture}, nil); err == nil {
		t.Fatal("failure replaced confirmed completion")
	}
	a.DispatchID = "again"
	if _, err := r.BeginIssueAttempt(ctx, a); err == nil {
		t.Fatal("started another attempt on a completed issue")
	}
	checkCompleted(t, r, a, true)
	checkCompleted(t, r, other, false)
}

func TestIssueFailureNotesStayScopedAcrossReopen(t *testing.T) {
	ctx := t.Context()
	path := t.TempDir() + "/attempts.db"
	a := issueAttempt()
	start := time.Now().UTC()
	for i, id := range []string{"first", "second", "third"} {
		t.Run(id, func(t *testing.T) {
			r := attemptRunner(t, path)
			a.DispatchID = id
			// A backward clock adjustment must not reorder attempts.
			at := start.Add(-time.Duration(i) * time.Minute)
			r.now = func() time.Time { return at }
			note, err := r.BeginIssueAttempt(ctx, a)
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 && note != nil {
				t.Fatal("unexpected prior note")
			}
			if i > 0 && (note == nil || note.Problem != failureFixture || !note.AttemptedAt.Equal(at.Add(time.Minute))) {
				t.Fatal("missing or stale failure note")
			}
			if _, err := r.BeginIssueAttempt(ctx, a); err == nil {
				t.Fatal("repeated dispatch accepted")
			}
			result := IssueResult{DispatchID: id, Problem: failureFixture}
			r.now = time.Now
			if err := r.ApplyIssueResult(ctx, result, nil); err != nil {
				t.Fatal(err)
			}
			if err := r.ApplyIssueResult(ctx, result, nil); err != nil {
				t.Fatal(err)
			}
			checkCompleted(t, r, a, false)
		})
	}
	r := attemptRunner(t, path)
	var failures int
	if err := r.db.QueryRow(`SELECT count(*) FROM issue_attempts WHERE problem IS NOT NULL`).Scan(&failures); err != nil || failures != 3 {
		t.Fatalf("failure rows=%d err=%v", failures, err)
	}
	other := IssueAttempt{DispatchID: "other", Repository: a.Repository, IssueID: "index-01-hook-wbw.1"}
	if note, err := r.BeginIssueAttempt(ctx, other); err != nil || note != nil {
		t.Fatalf("unrelated issue: note present=%v err=%v", note != nil, err)
	}
}

func TestIssueAttemptConcurrentResults(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	path := t.TempDir() + "/attempts.db"
	first, second := attemptRunner(t, path), attemptRunner(t, path)
	a := issueAttempt()
	if _, err := first.BeginIssueAttempt(ctx, a); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []IssueAttempt{
		{DispatchID: "overlap", Repository: a.Repository, IssueID: a.IssueID},
		{DispatchID: a.DispatchID, Repository: a.Repository, IssueID: "index-01-hook-wbw.1"},
		{DispatchID: "other", Repository: "", IssueID: a.IssueID},
		{DispatchID: "other", Repository: a.Repository, IssueID: ""},
	} {
		if _, err := second.BeginIssueAttempt(ctx, invalid); err == nil {
			t.Fatal("invalid binding or overlapping attempt accepted")
		}
	}
	// Both openers must see pending before either can record success.
	ready := make(chan struct{}, 2)
	release := make(chan struct{})
	verify := verifyPR(func(ctx context.Context, _ IssueAttempt, _ IssueResult) error {
		ready <- struct{}{}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	done := make(chan error, 2)
	for _, r := range []*Runner{first, second} {
		go func() {
			done <- r.ApplyIssueResult(ctx, IssueResult{DispatchID: a.DispatchID, PullRequest: 85, HeadSHA: head85}, verify)
		}()
	}
	for range 2 {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	close(release)
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	checkCompleted(t, second, a, true)
}

func TestIssueConcurrentStartsClaimOnce(t *testing.T) {
	path := t.TempDir() + "/attempts.db"
	first, second := attemptRunner(t, path), attemptRunner(t, path)
	start := make(chan struct{})
	done := make(chan error, 2)
	for _, r := range []*Runner{first, second} {
		go func() {
			a := issueAttempt()
			if r == second {
				a.DispatchID = "second"
			}
			<-start
			_, err := r.BeginIssueAttempt(t.Context(), a)
			done <- err
		}()
	}
	close(start)
	if one, two := <-done, <-done; (one == nil) == (two == nil) {
		t.Fatalf("expected exactly one accepted dispatch, got %v and %v", one, two)
	}
}

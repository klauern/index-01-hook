package actionrunner

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

type testHandler struct {
	calls                        atomic.Int32
	authorizations               atomic.Int32
	validate, authorize, execute error
}

func (h *testHandler) Validate(context.Context, Request) error { return h.validate }
func (h *testHandler) Authorize(context.Context, Request) error {
	h.authorizations.Add(1)
	return h.authorize
}
func (h *testHandler) Execute(context.Context, Request) error { h.calls.Add(1); return h.execute }

func closeTestRunner(t *testing.T, r *Runner) {
	t.Helper()
	if err := r.Close(); err != nil {
		t.Errorf("close runner: %v", err)
	}
}

func openTest(t *testing.T, path string, h Handler) *Runner {
	t.Helper()
	r, e := Open(context.Background(), path, Registry{"test": h})
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func TestReplayConcurrentAndReopen(t *testing.T) {
	path := t.TempDir() + "/actions.db"
	h := &testHandler{}
	r := openTest(t, path, h)
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			o := r.Run(context.Background(), []Request{{ID: "once", Name: "test"}})
			if o[0].Status != "succeeded" && o[0].Status != "running" {
				t.Errorf("status=%s reason=%s", o[0].Status, o[0].Reason)
			}
		}()
	}
	wg.Wait()
	if h.calls.Load() != 1 {
		t.Fatalf("calls=%d", h.calls.Load())
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	r = openTest(t, path, h)
	defer closeTestRunner(t, r)
	o := r.Run(context.Background(), []Request{{ID: "once", Name: "test"}})
	if o[0].Status != "succeeded" || h.calls.Load() != 1 {
		t.Fatalf("replay outcome=%+v calls=%d", o[0], h.calls.Load())
	}
}
func TestValidationAndPermissionAreSeparateAndFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name string
		v, a error
		want string
	}{{"invalid", errors.New("bad"), nil, "request validation failed"}, {"denied", nil, errors.New("denied"), "permission denied"}} {
		t.Run(tc.name, func(t *testing.T) {
			h := &testHandler{validate: tc.v, authorize: tc.a}
			r := openTest(t, t.TempDir()+"/a.db", h)
			defer closeTestRunner(t, r)
			o := r.Run(context.Background(), []Request{{ID: "x", Name: "test"}})
			if o[0].Status != "rejected" || o[0].Reason != tc.want || h.calls.Load() != 0 {
				t.Fatalf("outcome=%+v calls=%d", o[0], h.calls.Load())
			}
		})
	}
}
func TestUnsupportedDependencyAndIndependentAction(t *testing.T) {
	h := &testHandler{}
	r := openTest(t, t.TempDir()+"/a.db", h)
	defer closeTestRunner(t, r)
	o := r.Run(context.Background(), []Request{{ID: "bad", Name: "unknown"}, {ID: "blocked", Name: "test", DependsOn: []string{"bad"}}, {ID: "independent", Name: "test"}})
	if o[0].Reason != "unsupported action" || o[1].Reason == "" || o[2].Status != "succeeded" || h.calls.Load() != 1 {
		t.Fatalf("outcomes=%+v calls=%d", o, h.calls.Load())
	}
}
func TestUncertainResultDoesNotRetry(t *testing.T) {
	h := &testHandler{execute: errors.New("connection lost")}
	r := openTest(t, t.TempDir()+"/a.db", h)
	defer closeTestRunner(t, r)
	q := []Request{{ID: "uncertain", Name: "test"}}
	first := r.Run(context.Background(), q)
	second := r.Run(context.Background(), q)
	if first[0].Status != "uncertain" || second[0].Status != "uncertain" || h.calls.Load() != 1 {
		t.Fatalf("first=%+v second=%+v calls=%d", first, second, h.calls.Load())
	}
}
func TestRejectsCyclesAndChangedReplay(t *testing.T) {
	h := &testHandler{}
	r := openTest(t, t.TempDir()+"/a.db", h)
	defer closeTestRunner(t, r)
	cycle := r.Run(context.Background(), []Request{{ID: "a", Name: "test", DependsOn: []string{"b"}}, {ID: "b", Name: "test", DependsOn: []string{"a"}}})
	if cycle[0].Status != "skipped" || cycle[1].Status != "skipped" || h.calls.Load() != 0 {
		t.Fatalf("cycle outcomes=%+v calls=%d", cycle, h.calls.Load())
	}
	_ = r.Run(context.Background(), []Request{{ID: "reuse", Name: "test"}})
	changed := r.Run(context.Background(), []Request{{ID: "reuse", Name: "test", Target: "different"}})
	if changed[0].Status != "rejected" || changed[0].Reason != "action ID reused with different request" {
		t.Fatalf("changed replay: %+v", changed)
	}
	var conflicts int
	if err := r.db.QueryRow(`SELECT count(*) FROM action_audit WHERE reason='action ID reused with different request'`).Scan(&conflicts); err != nil {
		t.Fatal(err)
	}
	if conflicts != 1 {
		t.Fatalf("audited conflicts=%d", conflicts)
	}
}

func TestDuplicateIDsDoNotPoisonLaterClaim(t *testing.T) {
	h := &testHandler{}
	r := openTest(t, t.TempDir()+"/a.db", h)
	defer closeTestRunner(t, r)
	duplicate := r.Run(context.Background(), []Request{{ID: "same", Name: "test"}, {ID: "same", Name: "test", Target: "other"}})
	if duplicate[0].Status != "rejected" || duplicate[1].Status != "rejected" {
		t.Fatalf("duplicate outcomes=%+v", duplicate)
	}
	valid := r.Run(context.Background(), []Request{{ID: "same", Name: "test"}})
	if valid[0].Status != "succeeded" || h.calls.Load() != 1 {
		t.Fatalf("valid after duplicate=%+v calls=%d", valid, h.calls.Load())
	}
}

func TestInvalidIdentitiesAndJSONNeverExecute(t *testing.T) {
	h := &testHandler{}
	r := openTest(t, t.TempDir()+"/a.db", h)
	defer closeTestRunner(t, r)
	out := r.Run(context.Background(), []Request{
		{ID: "", Name: "test"},
		{ID: "named", Name: ""},
		{ID: "bad-json", Name: "test", Input: []byte(`{`)},
		{ID: "empty-json", Name: "test", Input: json.RawMessage{}},
	})
	for _, result := range out {
		if result.Status != "rejected" {
			t.Fatalf("invalid request outcome=%+v", result)
		}
	}
	if h.calls.Load() != 0 {
		t.Fatalf("invalid requests executed %d actions", h.calls.Load())
	}
	var claims, audits int
	if err := r.db.QueryRow(`SELECT count(*) FROM action_runs`).Scan(&claims); err != nil {
		t.Fatal(err)
	}
	if err := r.db.QueryRow(`SELECT count(*) FROM action_audit`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if claims != 0 || audits != len(out) {
		t.Fatalf("claims=%d audits=%d", claims, audits)
	}
}

func TestDependencySkipsPersistAcrossReopen(t *testing.T) {
	path := t.TempDir() + "/a.db"
	h := &testHandler{}
	r := openTest(t, path, h)
	out := r.Run(context.Background(), []Request{{ID: "blocked", Name: "test", DependsOn: []string{"missing"}}})
	if out[0].Status != "skipped" || h.calls.Load() != 0 {
		t.Fatalf("outcome=%+v calls=%d", out[0], h.calls.Load())
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	r = openTest(t, path, h)
	defer closeTestRunner(t, r)
	replayed := r.Run(context.Background(), []Request{{ID: "blocked", Name: "test", DependsOn: []string{"missing"}}})
	if replayed[0].Status != "skipped" || replayed[0].Reason != "invalid dependency graph" || h.calls.Load() != 0 {
		t.Fatalf("replayed=%+v calls=%d", replayed[0], h.calls.Load())
	}
}

func TestConcurrentOpenInitializesOneJournal(t *testing.T) {
	path := t.TempDir() + "/a.db"
	start := make(chan struct{})
	runners := make(chan *Runner, 2)
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			runner, err := Open(context.Background(), path, Registry{"test": &testHandler{}})
			if err != nil {
				errs <- err
				return
			}
			runners <- runner
		}()
	}
	close(start)
	for i := 0; i < 2; i++ {
		select {
		case err := <-errs:
			t.Fatalf("concurrent open: %v", err)
		case runner := <-runners:
			defer closeTestRunner(t, runner)
		}
	}
}

func TestConcurrentPrerequisiteWaitsWithoutClaimingDependents(t *testing.T) {
	path := t.TempDir() + "/actions.db"
	firstHandler := &testHandler{}
	secondHandler := &testHandler{}
	second := openTest(t, path, secondHandler)
	started := make(chan struct{})
	release := make(chan struct{})
	first := openTest(t, path, &blockingHandler{testHandler: firstHandler, started: started, release: release})
	if seeded := second.Run(context.Background(), []Request{{ID: "conflict", Name: "test"}}); seeded[0].Status != "succeeded" {
		t.Fatalf("seeded outcome=%+v", seeded)
	}
	requests := []Request{
		{ID: "grandchild", Name: "test", DependsOn: []string{"child"}},
		{ID: "child", Name: "test", DependsOn: []string{"parent"}},
		{ID: "parent", Name: "test"},
		{ID: "conflict", Name: "test", DependsOn: []string{"parent"}},
	}
	firstDone := make(chan []Outcome, 1)
	go func() { firstDone <- first.Run(context.Background(), requests) }()
	<-started
	waiting := second.Run(context.Background(), requests)
	var count int
	err := second.db.QueryRow(`SELECT count(*) FROM action_runs WHERE id IN ('child','grandchild')`).Scan(&count)
	close(release)
	got := <-firstDone
	if err != nil || count != 0 {
		t.Fatalf("dependents claimed while waiting: count=%d err=%v", count, err)
	}
	if waiting[2].Status != "running" || waiting[1].Status != "waiting" || waiting[0].Status != "waiting" {
		t.Fatalf("concurrent outcomes=%+v", waiting)
	}
	if waiting[3].Status != "rejected" || waiting[3].Reason != "action ID reused with different request" {
		t.Fatalf("conflicting action=%+v", waiting[3])
	}
	if got[2].Status != "succeeded" || got[1].Status != "succeeded" || got[0].Status != "succeeded" || got[3].Status != "rejected" {
		t.Fatalf("first outcomes=%+v", got)
	}
	if firstHandler.calls.Load() != 3 || secondHandler.calls.Load() != 1 {
		t.Fatalf("calls first=%d second=%d", firstHandler.calls.Load(), secondHandler.calls.Load())
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestReplayPrecedesChangedPermissionAndConcurrentOpenersDoNotDuplicate(t *testing.T) {
	path := t.TempDir() + "/a.db"
	firstHandler := &testHandler{}
	secondHandler := &testHandler{authorize: errors.New("permission changed")}
	second := openTest(t, path, secondHandler)
	started := make(chan struct{})
	release := make(chan struct{})
	blocking := &blockingHandler{testHandler: firstHandler, started: started, release: release}
	first := openTest(t, path, blocking)
	request := []Request{{ID: "shared", Name: "test"}}
	firstDone := make(chan []Outcome, 1)
	go func() { firstDone <- first.Run(context.Background(), request) }()
	<-started
	concurrent := second.Run(context.Background(), request)
	if concurrent[0].Status != "running" || secondHandler.calls.Load() != 0 || secondHandler.authorizations.Load() != 0 {
		t.Fatalf("concurrent=%+v duplicate calls=%d", concurrent, secondHandler.calls.Load())
	}
	close(release)
	if result := (<-firstDone)[0]; result.Status != "succeeded" {
		t.Fatalf("first=%+v", result)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	changedPermission := &testHandler{authorize: errors.New("revoked")}
	reopened := openTest(t, path, changedPermission)
	defer closeTestRunner(t, reopened)
	replay := reopened.Run(context.Background(), request)
	if replay[0].Status != "succeeded" || changedPermission.calls.Load() != 0 || changedPermission.authorizations.Load() != 0 {
		t.Fatalf("replay=%+v execute calls=%d", replay[0], changedPermission.calls.Load())
	}
}

type blockingHandler struct {
	testHandler *testHandler
	started     chan struct{}
	release     chan struct{}
	once        sync.Once
}

func (h *blockingHandler) Validate(ctx context.Context, q Request) error {
	return h.testHandler.Validate(ctx, q)
}
func (h *blockingHandler) Authorize(ctx context.Context, q Request) error {
	return h.testHandler.Authorize(ctx, q)
}
func (h *blockingHandler) Execute(context.Context, Request) error {
	h.testHandler.calls.Add(1)
	h.once.Do(func() {
		close(h.started)
		<-h.release
	})
	return nil
}

func TestRunningClaimsRemainRunningAfterRestart(t *testing.T) {
	path := t.TempDir() + "/actions.db"
	h := &testHandler{}
	r := openTest(t, path, h)
	parent := Request{ID: "parent", Name: "test"}
	transient := Request{ID: "transient", Name: "test", DependsOn: []string{"parent"}}
	persisted := Request{ID: "persisted", Name: "test", DependsOn: []string{"parent"}}
	for _, request := range []Request{parent, persisted} {
		hash, err := requestHash(request)
		if err != nil {
			t.Fatal(err)
		}
		if claimed, _ := r.claim(context.Background(), request, hash); !claimed {
			t.Fatalf("claim failed for %q", request.ID)
		}
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	r = openTest(t, path, h)
	defer closeTestRunner(t, r)

	outcomes := r.Run(context.Background(), []Request{parent, transient, persisted})
	if outcomes[0].Status != "running" || outcomes[1].Status != "waiting" || outcomes[2].Status != "running" {
		t.Fatalf("restart outcomes=%+v", outcomes)
	}
	var count int
	if err := r.db.QueryRow(`SELECT count(*) FROM action_runs WHERE id='transient'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("transient dependent has %d journal rows", count)
	}
	if h.calls.Load() != 0 || h.authorizations.Load() != 0 {
		t.Fatalf("handler calls=%d authorizations=%d", h.calls.Load(), h.authorizations.Load())
	}
}

func TestFinishRequiresOneUpdatedClaim(t *testing.T) {
	r := openTest(t, t.TempDir()+"/a.db", &testHandler{})
	defer closeTestRunner(t, r)
	q := Request{ID: "finish", Name: "test"}
	hash, err := requestHash(q)
	if err != nil {
		t.Fatal(err)
	}
	if claimed, _ := r.claim(context.Background(), q, hash); !claimed {
		t.Fatal("claim failed")
	}
	if _, err := r.db.Exec(`UPDATE action_runs SET status='succeeded' WHERE id='finish'`); err != nil {
		t.Fatal(err)
	}
	result := r.finish(context.Background(), q.ID, hash, Outcome{ID: q.ID, Name: q.Name, Status: "succeeded"})
	if result.Status != "uncertain" || result.Reason != "action outcome could not be journaled" {
		t.Fatalf("result=%+v", result)
	}
}

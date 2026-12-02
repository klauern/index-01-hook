package actionrunner

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

type testHandler struct {
	calls                        atomic.Int32
	validate, authorize, execute error
}

func (h *testHandler) Validate(context.Context, Request) error  { return h.validate }
func (h *testHandler) Authorize(context.Context, Request) error { return h.authorize }
func (h *testHandler) Execute(context.Context, Request) error   { h.calls.Add(1); return h.execute }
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
	defer r.Close()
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
			defer r.Close()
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
	defer r.Close()
	o := r.Run(context.Background(), []Request{{ID: "bad", Name: "unknown"}, {ID: "blocked", Name: "test", DependsOn: []string{"bad"}}, {ID: "independent", Name: "test"}})
	if o[0].Reason != "unsupported action" || o[1].Reason == "" || o[2].Status != "succeeded" || h.calls.Load() != 1 {
		t.Fatalf("outcomes=%+v calls=%d", o, h.calls.Load())
	}
}
func TestUncertainResultDoesNotRetry(t *testing.T) {
	h := &testHandler{execute: errors.New("connection lost")}
	r := openTest(t, t.TempDir()+"/a.db", h)
	defer r.Close()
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
	defer r.Close()
	cycle := r.Run(context.Background(), []Request{{ID: "a", Name: "test", DependsOn: []string{"b"}}, {ID: "b", Name: "test", DependsOn: []string{"a"}}})
	if cycle[0].Status == "succeeded" || cycle[1].Status == "succeeded" {
		t.Fatalf("cycle ran: %+v", cycle)
	}
	_ = r.Run(context.Background(), []Request{{ID: "reuse", Name: "test"}})
	changed := r.Run(context.Background(), []Request{{ID: "reuse", Name: "test", Target: "different"}})
	if changed[0].Status != "rejected" || changed[0].Reason != "action ID reused with different request" {
		t.Fatalf("changed replay: %+v", changed)
	}
}

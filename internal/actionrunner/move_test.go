package actionrunner

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type movePermissionFunc func(context.Context, string, Move) error

func (f movePermissionFunc) AuthorizeMove(ctx context.Context, id string, m Move) error {
	return f(ctx, id, m)
}

type moveFake struct {
	calls    int
	move     Move
	projects map[string][]string
	err      error
}

func (f *moveFake) MoveTask(_ context.Context, move Move) error {
	f.calls++
	f.move = move
	if f.err != nil {
		return f.err
	}
	from := f.projects[move.FromProjectID]
	index := slices.Index(from, move.TaskID)
	if index < 0 {
		return errors.New("task is not in source project")
	}
	f.projects[move.FromProjectID] = append(from[:index], from[index+1:]...)
	f.projects[move.ToProjectID] = append(f.projects[move.ToProjectID], move.TaskID)
	return nil
}

func openMoveRunner(t *testing.T, h Handler) *Runner {
	t.Helper()
	r, err := Open(t.Context(), t.TempDir()+"/actions.db", Registry{"move": h})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	return r
}

func TestMoveHandlerExactMovePermissionAndReplay(t *testing.T) {
	fake := &moveFake{projects: map[string][]string{"inbox": {"task-42", "unrelated"}, "work": {"existing"}}}
	authCalls := 0
	h, err := NewMoveHandler(movePermissionFunc(func(_ context.Context, id string, m Move) error {
		authCalls++
		if id != "move-1" || m != (Move{TaskID: "task-42", FromProjectID: "inbox", ToProjectID: "work"}) {
			t.Fatalf("authorization=%q %+v", id, m)
		}
		return nil
	}), fake)
	if err != nil {
		t.Fatal(err)
	}
	r := openMoveRunner(t, h)
	req := []Request{{ID: "move-1", Name: "move", Target: "task-42", Input: []byte(`{"fromProjectId":"inbox","toProjectId":"work"}`)}}
	out := r.Run(context.Background(), req)
	if out[0].Status != "succeeded" {
		t.Fatalf("outcome=%+v", out[0])
	}
	if replay := r.Run(context.Background(), req); replay[0] != out[0] {
		t.Fatalf("replay changed the result: %+v", replay)
	}
	req[0].Target = "other-task"
	out = r.Run(context.Background(), req)
	if out[0].Status != "rejected" || out[0].Reason != "action ID reused with different request" {
		t.Fatalf("changed replay=%+v", out[0])
	}
	want := Move{TaskID: "task-42", FromProjectID: "inbox", ToProjectID: "work"}
	if fake.calls != 1 || fake.move != want || authCalls != 1 {
		t.Fatalf("fake=%+v auth=%d", fake, authCalls)
	}
	if !slices.Equal(fake.projects["inbox"], []string{"unrelated"}) ||
		!slices.Equal(fake.projects["work"], []string{"existing", "task-42"}) {
		t.Fatalf("unexpected project membership: %v", fake.projects)
	}
}

func TestMoveHandlerRejectsInvalidInput(t *testing.T) {
	h, _ := NewMoveHandler(movePermissionFunc(func(context.Context, string, Move) error { return nil }), &moveFake{})
	inputs := []string{
		`{}`,
		`{"fromProjectId":"a","toProjectId":"b"} {}`,
		`{"fromProjectId":"a","toProjectId":""}`,
		`{"fromProjectId":"a","ToProjectId":"b"}`,
		`{"fromProjectId":"a"}`,
		`{"fromProjectId":"a","toProjectId":"a"}`,
		`{"fromProjectId":" a","toProjectId":"b"}`,
		`{"fromProjectId":"a","toProjectId":"b","extra":"x"}`,
		`{"fromProjectId":"a","fromProjectId":"b","toProjectId":"c"}`,
		`{"fromProjectId":null,"toProjectId":"b"}`,
	}
	for _, input := range inputs {
		if err := h.Validate(context.Background(), Request{Target: "task", Input: []byte(input)}); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
	for _, target := range []string{"", " task", "task "} {
		if err := h.Validate(context.Background(), Request{Target: target, Input: []byte(`{"fromProjectId":"a","toProjectId":"b"}`)}); err == nil {
			t.Errorf("accepted target %q", target)
		}
	}
}

func TestMoveHandlerDenialAndUncertaintyDoNotRetry(t *testing.T) {
	fake := &moveFake{projects: map[string][]string{"a": {"task"}, "b": {}}}
	h, _ := NewMoveHandler(movePermissionFunc(func(context.Context, string, Move) error { return errors.New("denied") }), fake)
	r := openMoveRunner(t, h)
	q := []Request{{ID: "denied", Name: "move", Target: "task", Input: []byte(`{"fromProjectId":"a","toProjectId":"b"}`)}}
	out := r.Run(context.Background(), q)
	if out[0].Status != "rejected" || fake.calls != 0 || !slices.Equal(fake.projects["a"], []string{"task"}) {
		t.Fatalf("denial=%+v calls=%d projects=%v", out[0], fake.calls, fake.projects)
	}

	uncertain := &moveFake{err: errors.New("provider uncertain"), projects: map[string][]string{"a": {"task"}, "b": {}}}
	h, _ = NewMoveHandler(movePermissionFunc(func(context.Context, string, Move) error { return nil }), uncertain)
	r = openMoveRunner(t, h)
	q[0].ID = "uncertain"
	first := r.Run(context.Background(), q)
	second := r.Run(context.Background(), q)
	if first[0].Status != "uncertain" || second[0].Status != "uncertain" || uncertain.calls != 1 {
		t.Fatalf("first=%+v second=%+v calls=%d", first[0], second[0], uncertain.calls)
	}
}

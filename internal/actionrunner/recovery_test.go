package actionrunner

import (
	"context"
	"testing"
	"time"
)

func TestElapsedTimeDoesNotReleaseInterruptedClaim(t *testing.T) {
	path := t.TempDir() + "/actions.db"
	h := &testHandler{}
	request := Request{ID: "shared", Name: "test"}
	hash, err := requestHash(request)
	if err != nil {
		t.Fatal(err)
	}
	first := openTest(t, path, h)
	first.now = func() time.Time { return time.Unix(0, 0) }
	claimed, existing := first.claim(context.Background(), request, hash)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if !claimed || existing != nil {
		t.Fatalf("initial claim: claimed=%t existing=%+v", claimed, existing)
	}

	reopened := openTest(t, path, h)
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	}()
	outcome := reopened.Run(context.Background(), []Request{request})[0]
	if outcome.Status != "running" || h.authorizations.Load() != 0 || h.calls.Load() != 0 {
		t.Fatalf("replay=%+v authorizations=%d calls=%d", outcome, h.authorizations.Load(), h.calls.Load())
	}
}

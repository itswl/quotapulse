package store

import (
	"context"
	"errors"
	"testing"
)

func value(t *testing.T, s *Store, c context.Context, key string) string {
	t.Helper()
	v, _, err := s.State(c, key)
	must(t, err)
	return v
}

func TestAtomicCommitsEverythingOrNothing(t *testing.T) {
	s := open(t)
	ran := 0
	must(t, s.Atomic(ctx, func(c context.Context) error {
		if !InTransaction(c) {
			t.Error("the context carries no transaction")
		}
		must(t, s.SetState(c, "a", "1"))
		must(t, s.SetState(c, "b", "2"))
		s.AfterCommit(c, func() { ran++ })
		if ran != 0 {
			t.Error("AfterCommit ran before the commit")
		}
		return nil
	}))
	if value(t, s, ctx, "a") != "1" || value(t, s, ctx, "b") != "2" || ran != 1 {
		t.Fatalf("a=%q b=%q ran=%d", value(t, s, ctx, "a"), value(t, s, ctx, "b"), ran)
	}

	boom := errors.New("boom")
	err := s.Atomic(ctx, func(c context.Context) error {
		must(t, s.SetState(c, "a", "changed"))
		s.AfterCommit(c, func() { ran++ })
		return boom
	})
	if !errors.Is(err, boom) || value(t, s, ctx, "a") != "1" || ran != 1 {
		t.Fatalf("err=%v a=%q ran=%d: a failed operation left a trace", err, value(t, s, ctx, "a"), ran)
	}
}

func TestARehearsalSeesItsChangesAndKeepsNone(t *testing.T) {
	s := open(t)
	must(t, s.SetState(ctx, "a", "before"))
	ran := false
	must(t, s.Rehearse(ctx, func(c context.Context) error {
		must(t, s.SetState(c, "a", "after"))
		if got := value(t, s, c, "a"); got != "after" {
			t.Errorf("inside, a = %q", got)
		}
		// Outside the transaction the committed state is still there: the
		// before of a before-and-after.
		if got := value(t, s, Outside(c), "a"); got != "before" {
			t.Errorf("outside, a = %q", got)
		}
		s.AfterCommit(c, func() { ran = true })
		return nil
	}))
	if value(t, s, ctx, "a") != "before" || ran {
		t.Fatalf("a = %q, announced = %v: a rehearsal changed something", value(t, s, ctx, "a"), ran)
	}
}

func TestNestedOperationsAreSavepoints(t *testing.T) {
	s := open(t)
	announced := []string{}
	must(t, s.Atomic(ctx, func(c context.Context) error {
		must(t, s.SetState(c, "outer", "kept"))
		// A failing inner operation takes back only its own part.
		err := s.Atomic(c, func(c context.Context) error {
			must(t, s.SetState(c, "inner", "dropped"))
			s.AfterCommit(c, func() { announced = append(announced, "failed inner") })
			return errors.New("no")
		})
		if err == nil {
			t.Error("the inner failure was swallowed")
		}
		// A rehearsal inside a real operation leaves it untouched.
		must(t, s.Rehearse(c, func(c context.Context) error {
			must(t, s.SetState(c, "outer", "rehearsed"))
			s.AfterCommit(c, func() { announced = append(announced, "rehearsal") })
			return nil
		}))
		must(t, s.Atomic(c, func(c context.Context) error {
			s.AfterCommit(c, func() { announced = append(announced, "inner") })
			return s.SetState(c, "second", "kept")
		}))
		return nil
	}))
	if value(t, s, ctx, "outer") != "kept" || value(t, s, ctx, "inner") != "" || value(t, s, ctx, "second") != "kept" {
		t.Fatalf("outer=%q inner=%q second=%q", value(t, s, ctx, "outer"), value(t, s, ctx, "inner"), value(t, s, ctx, "second"))
	}
	if len(announced) != 1 || announced[0] != "inner" {
		t.Fatalf("announced %v, want only what committed", announced)
	}
}

func TestOutsideWithoutATransactionIsTheSameContext(t *testing.T) {
	if Outside(ctx) != ctx {
		t.Fatal("Outside changed a context that had no transaction")
	}
}

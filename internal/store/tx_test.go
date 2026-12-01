package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itswl/quotapulse/internal/core"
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

// A panic inside an operation lets go of the database: the loop that
// recovers from it must still be able to write afterwards.
func TestAPanicRollsBackAndReleasesTheDatabase(t *testing.T) {
	s := open(t)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the panic was swallowed")
			}
		}()
		_ = s.Atomic(ctx, func(c context.Context) error {
			must(t, s.SetState(c, "a", "half"))
			panic("boom")
		})
	}()
	if got := value(t, s, ctx, "a"); got != "" {
		t.Fatalf("a panicked operation left %q behind", got)
	}
	done := make(chan error, 1)
	go func() { done <- s.SetState(ctx, "a", "after") }()
	select {
	case err := <-done:
		must(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("the database is still held by the panicked transaction")
	}
}

func TestOutsideWithoutATransactionIsTheSameContext(t *testing.T) {
	if Outside(ctx) != ctx {
		t.Fatal("Outside changed a context that had no transaction")
	}
}

// Every query must go through q(ctx): one that reaches for the pool while an
// operation holds the write lock waits on it for the whole busy timeout and
// fails. The few that must stay outside any transaction are named here.
func TestEveryQueryGoesThroughTheOperationsTransaction(t *testing.T) {
	allowed := []string{
		"func (s *Store) Close() error { return s.db.Close() }",
		`s.db.QueryRowContext(ctx, "PRAGMA user_version")`,
		"s.db.BeginTx(ctx, nil)",
		`s.db.ExecContext(ctx, "VACUUM INTO ?", path)`,
		"return s.db\n",
	}
	files, err := filepath.Glob("*.go")
	must(t, err)
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(file)
		must(t, err)
		text := string(raw)
		for _, ok := range allowed {
			text = strings.ReplaceAll(text, ok, "")
		}
		if i := strings.Index(text, "s.db"); i >= 0 {
			line := strings.Count(string(raw[:min(len(raw), i)]), "\n") + 1
			t.Errorf("%s:~%d reaches for the pool instead of q(ctx)", file, line)
		}
	}
}

// A proposal is decided once: a decision made from a stale reading finds it
// decided. What it answered is kept sealed, and an answer a build before the
// sealing left in the clear still reads.
func TestAProposalIsDecidedOnceAndItsAnswerKeptSealed(t *testing.T) {
	s := open(t)
	p := core.Proposal{Op: "update_settings", Input: []byte(`{"runway_days":9}`), State: core.ProposalPending,
		Agent: core.Actor{Kind: core.ActorAgent, ID: "agt_x", Name: "x"}}
	must(t, s.SaveProposal(ctx, &p))

	approved := p
	approved.State, approved.Result = core.ProposalApproved, []byte(`{"key":"qp_secret"}`)
	must(t, s.DecideProposal(ctx, approved, core.ProposalPending))
	rejected := p
	rejected.State = core.ProposalRejected
	if err := s.DecideProposal(ctx, rejected, core.ProposalPending); !errors.Is(err, ErrStale) {
		t.Fatalf("decided twice: %v", err)
	}
	var raw []byte
	must(t, s.db.QueryRowContext(ctx, "SELECT result FROM proposals WHERE id = ?", p.ID).Scan(&raw))
	if strings.Contains(string(raw), "qp_secret") {
		t.Fatal("the answer is stored in the clear")
	}
	got, err := s.Proposal(ctx, p.ID)
	must(t, err)
	if got.State != core.ProposalApproved || string(got.Result) != `{"key":"qp_secret"}` {
		t.Fatalf("got %s %s", got.State, got.Result)
	}

	_, err = s.db.ExecContext(ctx, "UPDATE proposals SET result = ? WHERE id = ?", `{"ok":true}`, p.ID)
	must(t, err)
	if old, _ := s.Proposal(ctx, p.ID); string(old.Result) != `{"ok":true}` {
		t.Fatalf("an answer in the clear = %s", old.Result)
	}
}

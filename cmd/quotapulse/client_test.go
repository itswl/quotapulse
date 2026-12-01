package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itswl/quotapulse/internal/api"
	"github.com/itswl/quotapulse/internal/core"
	"github.com/itswl/quotapulse/internal/engine"
	"github.com/itswl/quotapulse/internal/ops"
	"github.com/itswl/quotapulse/internal/secret"
	"github.com/itswl/quotapulse/internal/store"
)

func TestTheCommandLineCallsOperations(t *testing.T) {
	keys := secret.FromPassphrase("test")
	st, err := store.Open(filepath.Join(t.TempDir(), "quotapulse.db"), keys)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := engine.New(engine.Options{Store: st, Log: quiet})
	server := httptest.NewServer((&api.Server{Engine: e, Keys: keys, Password: "pw", Log: quiet, Ops: ops.New(e, quiet)}).Handler())
	defer server.Close()
	name, scopes, propose := "shell-agent", []string{core.ScopeRead, core.ScopeAct}, []string{core.ScopeAdmin}
	agent, err := e.CreateAgent(context.Background(), engine.AgentInput{Name: &name, Scopes: &scopes, Propose: &propose})
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	stdout = &out
	defer func() { stdout = os.Stdout }()
	flags := []string{"--url", server.URL + "/", "--token", agent.Key}

	if err := runOps(flags); err != nil {
		t.Fatal(err)
	}
	listing := out.String()
	for _, want := range []string{"shell-agent may call", "whoami", "update_settings", "(by proposal: the person decides)", "delete_date"} {
		if !strings.Contains(listing, want) {
			t.Errorf("the listing lacks %q:\n%s", want, listing)
		}
	}

	out.Reset()
	if err := runCall(append(flags, "add_date", `{"title": "Rent", "freq": "monthly",`, `"day": 1}`), nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"title": "Rent"`) {
		t.Errorf("add_date answered %s", out.String())
	}
	out.Reset()
	if err := runCall(append(flags, "list_dates"), strings.NewReader(`{"query": "rent"}`)); err != nil || !strings.Contains(out.String(), "Rent") {
		t.Errorf("input on stdin: %v %s", err, out.String())
	}

	err = runCall(append(flags, "complete_date", `{"date": "Nothing"}`), nil)
	if err == nil || !strings.Contains(err.Error(), "not_found") || !strings.Contains(err.Error(), "list_dates") {
		t.Errorf("a refusal reads well in a shell: %v", err)
	}
	if err := runCall(append(flags, "add_date", `{not json`), nil); err == nil {
		t.Error("broken JSON was sent")
	}
	if err := runCall([]string{"--url", "", "--token", "", "whoami"}, nil); err == nil || !strings.Contains(err.Error(), "QUOTAPULSE_URL") {
		t.Errorf("no server: %v", err)
	}
}

package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itswl/quotapulse/internal/core"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// A key file that is lost must not quietly be replaced under a database
// that holds credentials: they could never be read again, and whatever was
// saved afterwards could not be read with the old key either — no single
// key would read the database. So the start stops, says why, and leaves
// things as they were; export still reads what it can.
func TestALostKeyFileIsNotReplacedUnderStoredCredentials(t *testing.T) {
	dir := t.TempDir()
	cfg := config{DataDir: dir}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()

	// A first start makes the key file, and says so.
	e, keys, err := open(cfg, log, true)
	must(t, err)
	if !keys.CreatedKeyFile() {
		t.Fatal("the first start did not report the key file it made")
	}
	account := core.Account{Name: "A", Provider: "deepseek", Credential: map[string]string{"api_key": "k"}, Enabled: true}
	must(t, e.Store().CreateAccount(ctx, &account, time.Now()))
	must(t, e.Store().Close())

	// The key file is lost: the next start refuses, names the file, and
	// does not leave a new one behind for the start after that to trust.
	keyFile := keys.KeyFile()
	must(t, os.Remove(keyFile))
	_, _, err = open(cfg, log, true)
	if err == nil || !strings.Contains(err.Error(), filepath.Base(keyFile)) || !strings.Contains(err.Error(), "QUOTAPULSE_SECRET") {
		t.Fatalf("a start with a lost key file went ahead: %v", err)
	}
	if _, statErr := os.Stat(keyFile); !os.IsNotExist(statErr) {
		t.Fatalf("a new key file was left behind: %v", statErr)
	}

	// Export reads on with a key that is written nowhere: what can be read
	// without the credentials still leaves.
	e, keys, err = open(cfg, log, false)
	must(t, err)
	defer e.Store().Close()
	if keys.KeyFile() != "" || keys.CreatedKeyFile() {
		t.Fatalf("export made a key file after all: %q", keys.KeyFile())
	}
	accounts, err := e.Store().Accounts(ctx)
	must(t, err)
	if len(accounts) != 1 || !accounts[0].Unreadable {
		t.Fatalf("accounts = %+v", accounts)
	}
	if _, statErr := os.Stat(keyFile); !os.IsNotExist(statErr) {
		t.Fatalf("export left a key file behind: %v", statErr)
	}

	// With nothing stored to lose, a missing key file is simply made.
	_, keys, err = open(config{DataDir: t.TempDir()}, log, true)
	if err != nil || !keys.CreatedKeyFile() {
		t.Fatalf("a fresh install: created=%v %v", keys.CreatedKeyFile(), err)
	}
}

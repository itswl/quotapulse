package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itswl/quotapulse/internal/core"
)

func TestLoadConfig(t *testing.T) {
	t.Setenv("QUOTAPULSE_LISTEN", "")
	cfg := loadConfig()
	if cfg.Listen != ":8080" || cfg.DataDir != "data" || cfg.Password != "" || cfg.Mute || cfg.AllowPrivate || cfg.TrustProxy {
		t.Fatalf("defaults = %+v", cfg)
	}

	t.Setenv("QUOTAPULSE_MUTE", "yes")
	t.Setenv("QUOTAPULSE_ALLOW_PRIVATE", "TRUE")
	t.Setenv("QUOTAPULSE_TRUST_PROXY", "1")
	t.Setenv("QUOTAPULSE_LOG_LEVEL", "debug")
	cfg = loadConfig()
	if !cfg.Mute || !cfg.AllowPrivate || !cfg.TrustProxy || cfg.LogLevel != "debug" {
		t.Fatalf("flags = %+v", cfg)
	}

	t.Setenv("QUOTAPULSE_MUTE", "0")
	t.Setenv("QUOTAPULSE_ALLOW_PRIVATE", "off")
	cfg = loadConfig()
	if cfg.Mute || cfg.AllowPrivate {
		t.Fatalf("off values read as on: %+v", cfg)
	}
}

func TestListensBeyondLoopback(t *testing.T) {
	for addr, want := range map[string]bool{
		":8080":            true,
		"0.0.0.0:8080":     true,
		"[::]:8080":        true,
		"192.168.1.5:8080": true,
		"127.0.0.1:8080":   false,
		"[::1]:8080":       false,
		"localhost:8080":   false,
		"garbage":          true,
	} {
		if got := listensBeyondLoopback(addr); got != want {
			t.Errorf("listensBeyondLoopback(%q) = %v, want %v", addr, got, want)
		}
	}
}

func TestSetupLinkUsesALocalAddress(t *testing.T) {
	for listen, wantHost := range map[string]string{
		":8080":          "localhost:8080",
		"0.0.0.0:8080":   "localhost:8080",
		"[::]:9000":      "localhost:9000",
		"127.0.0.1:9000": "127.0.0.1:9000",
		"example.test":   "localhost:8080",
	} {
		if got := localAddress(listen); got != wantHost {
			t.Errorf("localAddress(%q) = %q, want %q", listen, got, wantHost)
		}
	}
	link := setupLink(":8080", "CODE42")
	if link != "http://localhost:8080/#setup=CODE42" {
		t.Fatalf("setupLink = %q", link)
	}
}

func TestRunDispatchesLocalCommands(t *testing.T) {
	for _, args := range [][]string{{"version"}, {"-v"}, {"--version"}, {"help"}, {"-h"}, {"--help"}} {
		if err := run(args); err != nil {
			t.Errorf("run(%v) = %v", args, err)
		}
	}
	if err := run([]string{"bogus-command"}); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("run(bogus) = %v", err)
	}
}

func TestNewLoggerLevels(t *testing.T) {
	for _, cfg := range []config{
		{LogFormat: "json", LogLevel: "debug"},
		{LogFormat: "text", LogLevel: "warn"},
		{LogFormat: "text", LogLevel: "nonsense"},
		{LogFormat: "json", LogLevel: ""},
	} {
		if newLogger(cfg) == nil {
			t.Errorf("newLogger(%+v) = nil", cfg)
		}
	}
	// A JSON logger writes JSON, at the configured level.
	var buf bytes.Buffer
	old := os.Stderr
	r, w, _ := os.Pipe()
	os.Stderr = w
	newLogger(config{LogFormat: "json", LogLevel: "info"}).Info("hello")
	w.Close()
	os.Stderr = old
	_, _ = io.Copy(&buf, r)
	if !strings.Contains(buf.String(), `"msg":"hello"`) {
		t.Fatalf("json log = %q", buf.String())
	}
}

func TestHealthcheck(t *testing.T) {
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"status":"ready"}`))
	}))
	defer okSrv.Close()
	if err := healthcheck(config{Listen: strings.TrimPrefix(okSrv.URL, "http://")}); err != nil {
		t.Fatalf("healthy server: %v", err)
	}

	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("not yet"))
	}))
	defer badSrv.Close()
	if err := healthcheck(config{Listen: strings.TrimPrefix(badSrv.URL, "http://")}); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("unready server: %v", err)
	}

	if err := healthcheck(config{Listen: "127.0.0.1:1"}); err == nil {
		t.Fatal("a closed port health-checked clean")
	}
	if err := healthcheck(config{Listen: "no-port-here"}); err == nil {
		t.Fatal("an unparsable listen address health-checked clean")
	}
}

func TestWritableRefusesAnImpossibleDirectory(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writable(filepath.Join(file, "sub")); err == nil || !strings.Contains(err.Error(), "cannot be created") {
		t.Fatalf("writable under a file = %v", err)
	}
	if err := writable(filepath.Join(t.TempDir(), "fine")); err != nil {
		t.Fatalf("writable normal dir = %v", err)
	}
}

// firstRun seeds settings once (and a named bootstrap, when it cannot be
// read, says so), and announceSetup only speaks while there is truly no
// password.
func TestFirstRunAndSetupAnnouncement(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()

	dir := t.TempDir()
	e, _, err := open(config{DataDir: dir}, log, true)
	must(t, err)
	cfg := config{DataDir: dir, Timezone: "Asia/Tokyo", Language: "zh"}
	must(t, firstRun(ctx, e, cfg, log))
	settings, err := e.Settings(ctx)
	must(t, err)
	if settings.Timezone != "Asia/Tokyo" || settings.Language != "zh" {
		t.Fatalf("firstRun settings = %+v", settings)
	}
	// A second call finds the settings already there and leaves them.
	must(t, firstRun(ctx, e, config{DataDir: dir, Timezone: "UTC"}, log))
	settings, _ = e.Settings(ctx)
	if settings.Timezone != "Asia/Tokyo" {
		t.Fatalf("second firstRun overwrote settings: %+v", settings)
	}

	// While no password is set, a one-time code is issued for the log link.
	must(t, announceSetup(ctx, e.Store(), cfg, log))
	if _, ok, err := e.Store().SetupCode(ctx); err != nil || !ok {
		t.Fatalf("no setup code after announceSetup: ok=%v err=%v", ok, err)
	}
	// With a password in place it says nothing (and issues nothing new).
	must(t, e.Store().SetPasswordVerifier(ctx, []byte("verifier")))
	before, _, _ := e.Store().SetupCode(ctx)
	must(t, announceSetup(ctx, e.Store(), cfg, log))
	after, _, _ := e.Store().SetupCode(ctx)
	if before.Hash != after.Hash {
		t.Fatal("announceSetup issued a fresh code over an existing password")
	}
	must(t, e.Store().Close())

	// A bootstrap bundle that cannot be read stops a fresh install.
	dir2 := t.TempDir()
	e2, _, err := open(config{DataDir: dir2}, log, true)
	must(t, err)
	defer e2.Store().Close()
	if err := firstRun(ctx, e2, config{DataDir: dir2, Bootstrap: filepath.Join(dir2, "missing.json")}, log); err == nil || !strings.Contains(err.Error(), "bootstrap") {
		t.Fatalf("missing bootstrap = %v", err)
	}
}

// resetPassword forgets the stored password, prints a one-time link, and
// refuses to run while a password comes from the environment.
func TestResetPassword(t *testing.T) {
	cfg := config{DataDir: t.TempDir()}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	e, _, err := open(cfg, log, true)
	must(t, err)
	must(t, e.Store().SetPasswordVerifier(context.Background(), []byte("verifier")))
	must(t, e.Store().Close())

	out := captureStdout(t, func() error { return resetPassword(cfg) })
	if !strings.Contains(out, "password is forgotten") || !strings.Contains(out, "#setup=") {
		t.Fatalf("resetPassword said %q", out)
	}
	e, _, err = open(cfg, log, true)
	must(t, err)
	defer e.Store().Close()
	verifier, err := e.Store().PasswordVerifier(context.Background())
	must(t, err)
	if verifier != nil {
		t.Fatal("the password survived reset-password")
	}
	if _, ok, err := e.Store().SetupCode(context.Background()); err != nil || !ok {
		t.Fatalf("no setup code after reset: ok=%v err=%v", ok, err)
	}

	envCfg := cfg
	envCfg.Password = "from-env"
	if err := resetPassword(envCfg); err == nil || !strings.Contains(err.Error(), "QUOTAPULSE_PASSWORD") {
		t.Fatalf("resetPassword with env password = %v", err)
	}
}

func captureStdout(t *testing.T, fn func() error) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	must(t, err)
	os.Stdout = w
	fnErr := fn()
	w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	must(t, fnErr)
	return buf.String()
}

// export writes a bundle file with owner-only permissions, and import
// merges it into a fresh data directory.
func TestExportThenImport(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()
	cfg := config{DataDir: dir}
	e, _, err := open(cfg, log, true)
	must(t, err)
	account := core.Account{Name: "Exportable", Provider: "deepseek", Credential: map[string]string{"api_key": "k"}, Enabled: true}
	must(t, e.Store().CreateAccount(context.Background(), &account, time.Now()))
	must(t, e.Store().Close())

	out := filepath.Join(t.TempDir(), "bundle.json")
	must(t, runExport(cfg, []string{"-o", out}))
	info, err := os.Stat(out)
	must(t, err)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("export file mode = %v", info.Mode().Perm())
	}
	raw, err := os.ReadFile(out)
	must(t, err)
	if !strings.Contains(string(raw), "Exportable") || strings.Contains(string(raw), `"api_key": "k"`) {
		t.Fatalf("export = %s", raw)
	}

	dir2 := t.TempDir()
	must(t, runImport(config{DataDir: dir2}, []string{out}))
	e2, _, err := open(config{DataDir: dir2}, log, true)
	must(t, err)
	defer e2.Store().Close()
	accounts, err := e2.Store().Accounts(context.Background())
	must(t, err)
	if len(accounts) != 1 || accounts[0].Name != "Exportable" {
		t.Fatalf("imported accounts = %+v", accounts)
	}

	if err := runImport(config{DataDir: t.TempDir()}, nil); err == nil {
		t.Fatal("import without a file argument succeeded")
	}
}

// The serve/demo entry points refuse bad input before binding anything.
func TestServeAndDemoRefuseBadInput(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := serve(config{DataDir: filepath.Join(file, "sub")}); err == nil {
		t.Fatal("serve with an impossible data directory started")
	}
	if err := runDemo(config{Listen: "127.0.0.1:0", DataDir: t.TempDir()}, []string{"--at", "whenever"}); err == nil || !strings.Contains(err.Error(), "RFC 3339") {
		t.Fatalf("demo with a bogus --at = %v", err)
	}
	if err := runDemo(config{Listen: "127.0.0.1:0", DataDir: t.TempDir()}, []string{"--bogus"}); err == nil {
		t.Fatal("demo with an unknown flag started")
	}
}

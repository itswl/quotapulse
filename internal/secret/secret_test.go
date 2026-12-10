package secret

import (
	"bytes"
	"crypto/pbkdf2"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSealRoundTrip(t *testing.T) {
	k := FromPassphrase("correct horse battery staple")
	sealed, err := k.Seal([]byte(`{"api_key":"sk-test-0001"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(sealed), "v1:") || bytes.Contains(sealed, []byte("sk-test")) {
		t.Fatalf("sealed = %s", sealed)
	}
	opened, err := k.Open(sealed)
	if err != nil || string(opened) != `{"api_key":"sk-test-0001"}` {
		t.Fatalf("opened = %s, %v", opened, err)
	}

	// Sealing twice must not give the same bytes: equal ciphertexts would
	// reveal that two accounts share a key.
	again, _ := k.Seal([]byte(`{"api_key":"sk-test-0001"}`))
	if bytes.Equal(sealed, again) {
		t.Error("the nonce was reused")
	}
}

// Before the stretch was raised, a passphrase-derived keyring sealed and
// verified at the old cost. A database written then must still open and
// its password still check, while everything new uses the raised cost.
func TestLegacyStretchStillReads(t *testing.T) {
	old, err := fromMaster(mustStretch(t, "correct horse", legacyStretchIterations))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := old.Seal([]byte("old payload"))
	if err != nil {
		t.Fatal(err)
	}
	oldVerifier := stretch("hunter2-hunter2", old.salt, legacyStretchIterations)

	k := FromPassphrase("correct horse")
	if opened, err := k.Open(sealed); err != nil || string(opened) != "old payload" {
		t.Fatalf("legacy seal opened as %q, %v", opened, err)
	}
	if !k.CheckPassword("hunter2-hunter2", oldVerifier) {
		t.Error("a legacy verifier no longer checks")
	}
	if k.CheckPassword("hunter3-hunter3", oldVerifier) {
		t.Error("a wrong guess checks against a legacy verifier")
	}
	// And the new cost is what new values use: a legacy-only keyring must
	// not open what this keyring seals.
	fresh, _ := k.Seal([]byte("new payload"))
	if _, err := old.Open(fresh); !errors.Is(err, ErrUnreadable) {
		t.Errorf("a legacy keyring opened a current seal: %v", err)
	}
}

func mustStretch(t *testing.T, passphrase string, iterations int) []byte {
	t.Helper()
	key, err := pbkdf2.Key(sha256.New, passphrase, []byte(stretchSalt), iterations, 32)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestOpenRejectsWhatItDidNotSeal(t *testing.T) {
	k := FromPassphrase("one")
	sealed, _ := k.Seal([]byte("payload"))

	if _, err := FromPassphrase("two").Open(sealed); !errors.Is(err, ErrUnreadable) {
		t.Errorf("another key opened it: %v", err)
	}
	tampered := append([]byte(nil), sealed...)
	tampered[len(tampered)-3] ^= 1
	if _, err := k.Open(tampered); !errors.Is(err, ErrUnreadable) {
		t.Errorf("a tampered value opened: %v", err)
	}
	for _, junk := range []string{"", "plaintext", "v1:", "v1:!!!", "v2:abcd"} {
		if _, err := k.Open([]byte(junk)); !errors.Is(err, ErrUnreadable) {
			t.Errorf("Open(%q) = %v", junk, err)
		}
	}
}

func TestSealJSON(t *testing.T) {
	k := FromPassphrase("x")
	sealed, err := k.SealJSON(map[string]string{"url": "https://hook.example/abc"})
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]string
	if err := k.OpenJSON(sealed, &back); err != nil || back["url"] != "https://hook.example/abc" {
		t.Fatalf("back = %v, %v", back, err)
	}
}

func TestKeyFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	first, err := Load("", dir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, keyFile))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("key file mode = %v", info.Mode().Perm())
	}
	sealed, _ := first.Seal([]byte("payload"))

	// A restart reads the same key back.
	second, err := Load("", dir)
	if err != nil {
		t.Fatal(err)
	}
	if opened, err := second.Open(sealed); err != nil || string(opened) != "payload" {
		t.Fatalf("after restart: %s, %v", opened, err)
	}
	if second.KeyFile() != filepath.Join(dir, keyFile) {
		t.Errorf("KeyFile() = %q", second.KeyFile())
	}

	// A damaged key file must stop the start, not be silently replaced:
	// replacing it would orphan every stored credential.
	if err := os.WriteFile(filepath.Join(dir, keyFile), []byte("oops"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("", dir); err == nil {
		t.Fatal("a damaged key file was accepted")
	}
}

func TestPassphraseIsStable(t *testing.T) {
	sealed, _ := FromPassphrase("same").Seal([]byte("payload"))
	if opened, err := FromPassphrase("same").Open(sealed); err != nil || string(opened) != "payload" {
		t.Fatalf("the same passphrase must give the same key: %v", err)
	}
	if FromPassphrase("same").KeyFile() != "" {
		t.Error("a key from a passphrase has no key file")
	}
}

func TestLoadWithoutCreatingLeavesNoKeyFileBehind(t *testing.T) {
	dir := t.TempDir()
	keys, err := LoadWithoutCreating("", dir)
	if err != nil {
		t.Fatal(err)
	}
	if keys.KeyFile() != "" || keys.CreatedKeyFile() {
		t.Errorf("a keyring made for this process names a file: %q, created=%v", keys.KeyFile(), keys.CreatedKeyFile())
	}
	if _, err := os.Stat(filepath.Join(dir, keyFile)); !os.IsNotExist(err) {
		t.Fatalf("a key file was written: %v", err)
	}
	// It is a key like any other for the process that holds it.
	sealed, err := keys.Seal([]byte("payload"))
	if err != nil {
		t.Fatal(err)
	}
	if opened, err := keys.Open(sealed); err != nil || string(opened) != "payload" {
		t.Fatalf("the ephemeral key: %s, %v", opened, err)
	}

	// With a passphrase there is no file either way.
	if k, err := LoadWithoutCreating("passphrase", dir); err != nil || k.KeyFile() != "" || k.CreatedKeyFile() {
		t.Fatalf("a passphrase keyring: %q %v %v", k.KeyFile(), k.CreatedKeyFile(), err)
	}

	// Once Load has made the file, it is read like any other, and not
	// reported as made.
	made, err := Load("", dir)
	if err != nil || !made.CreatedKeyFile() {
		t.Fatalf("Load did not report the file it made: %v %v", made.CreatedKeyFile(), err)
	}
	read, err := LoadWithoutCreating("", dir)
	if err != nil {
		t.Fatal(err)
	}
	if read.KeyFile() != filepath.Join(dir, keyFile) || read.CreatedKeyFile() {
		t.Errorf("an existing key file: %q, created=%v", read.KeyFile(), read.CreatedKeyFile())
	}
	sealed, _ = made.Seal([]byte("payload"))
	if opened, err := read.Open(sealed); err != nil || string(opened) != "payload" {
		t.Error("the key read back is not the one that was made")
	}
}

func TestSession(t *testing.T) {
	k := FromPassphrase("x")
	now := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	expires := now.Add(30 * 24 * time.Hour)
	verifier := k.Verifier("hunter2")
	token := k.Session(verifier, expires)

	got, ok := k.CheckSession(verifier, token, now)
	if !ok || !got.Equal(expires) {
		t.Fatalf("CheckSession = %v, %v", got, ok)
	}
	if _, ok := k.CheckSession(verifier, token, expires); ok {
		t.Error("an expired session passed")
	}
	if _, ok := k.CheckSession(k.Verifier("changed"), token, now); ok {
		t.Error("a session survived a password change")
	}
	if _, ok := k.CheckSession(nil, token, now); ok {
		t.Error("a session passed with no password at all")
	}
	other := FromPassphrase("y")
	if _, ok := other.CheckSession(other.Verifier("hunter2"), token, now); ok {
		t.Error("a session from another install passed")
	}

	// Pushing the expiry forward must break the signature.
	body, signature, _ := strings.Cut(token, ".")
	forged := k.Session(verifier, expires.Add(365*24*time.Hour))
	forgedBody, _, _ := strings.Cut(forged, ".")
	if _, ok := k.CheckSession(verifier, forgedBody+"."+signature, now); ok {
		t.Error("a forged expiry passed")
	}
	for _, junk := range []string{"", ".", body, body + ".", "a.b", token + "x"} {
		if _, ok := k.CheckSession(verifier, junk, now); ok {
			t.Errorf("CheckSession(%q) passed", junk)
		}
	}
	if k.Session(verifier, expires) == token {
		t.Error("two sessions must not be identical")
	}
}

func TestTokens(t *testing.T) {
	a, b := NewToken(), NewToken()
	if a == b || !strings.HasPrefix(a, TokenPrefix) || len(a) != len(TokenPrefix)+32 {
		t.Fatalf("tokens: %q %q", a, b)
	}
	if HashToken(a) == HashToken(b) || len(HashToken(a)) != 64 {
		t.Error("hashes")
	}
	if first, again := HashToken(a), HashToken(a); first != again {
		t.Error("hashing must be deterministic")
	}
}

func TestCheckPassword(t *testing.T) {
	k := FromPassphrase("x")
	verifier := k.Verifier("hunter2")
	if !k.CheckPassword("hunter2", verifier) {
		t.Error("the password was refused")
	}
	for _, guess := range []string{"", "hunter", "hunter22", "Hunter2", "hunter2 "} {
		if k.CheckPassword(guess, verifier) {
			t.Errorf("CheckPassword(%q) passed", guess)
		}
	}
	if k.CheckPassword("", nil) || k.CheckPassword("hunter2", nil) {
		t.Error("a guess passed with no password at all")
	}
}

func TestVerifierIsPerInstall(t *testing.T) {
	// Nothing worked out against one install's verifier holds for another's.
	x, y := FromPassphrase("x"), FromPassphrase("y")
	if bytes.Equal(x.Verifier("hunter2"), y.Verifier("hunter2")) {
		t.Error("two installs stretch a password alike")
	}
	if !bytes.Equal(x.Verifier("hunter2"), FromPassphrase("x").Verifier("hunter2")) {
		t.Error("an install must stretch a password alike every time, on every start")
	}
}

func TestSetupCode(t *testing.T) {
	a, b := NewSetupCode(), NewSetupCode()
	if a == b || len(a) != 26 || strings.Trim(a, "abcdefghijklmnopqrstuvwxyz234567") != "" {
		t.Fatalf("setup codes: %q %q", a, b)
	}
}

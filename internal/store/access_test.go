package store

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/itswl/quotapulse/internal/secret"
)

// Neither the password nor the setup code is configuration, and neither is
// ever stored as it is: the password as its verifier, the code as a hash.
func TestThePasswordIsKeptAsItsVerifierAndTheSetupCodeOnlyAsAHash(t *testing.T) {
	s := open(t)
	if got, err := s.PasswordVerifier(ctx); err != nil || got != nil {
		t.Fatalf("a fresh install has no password yet: %x, %v", got, err)
	}
	if got, ok, err := s.SetupCode(ctx); err != nil || ok {
		t.Fatalf("a fresh install has no setup code: %+v, %v, %v", got, ok, err)
	}

	code := secret.NewSetupCode()
	expires := t0.Add(15 * time.Minute)
	must(t, s.SetSetupCode(ctx, SetupCode{Hash: secret.HashToken(code), Expires: expires}))
	got, ok, err := s.SetupCode(ctx)
	must(t, err)
	if !ok || got.Hash != secret.HashToken(code) || !got.Expires.Equal(expires) {
		t.Fatalf("setup code = %+v, %v, %v", got, ok, err)
	}
	if raw, _, _ := s.State(ctx, setupKey); strings.Contains(raw, code) {
		t.Fatalf("the setup code is stored in the clear: %q", raw)
	}

	// Choosing the password keeps its verifier, base64, and retires the
	// code: there is nothing left to set up.
	verifier := s.keys.Verifier("correct horse battery staple")
	must(t, s.SetPasswordVerifier(ctx, verifier))
	back, err := s.PasswordVerifier(ctx)
	must(t, err)
	if !bytes.Equal(back, verifier) {
		t.Fatalf("verifier = %x, want %x", back, verifier)
	}
	if raw, _, _ := s.State(ctx, passwordKey); raw != base64.StdEncoding.EncodeToString(verifier) {
		t.Fatalf("the verifier is not stored base64: %q", raw)
	}
	if _, ok, _ := s.SetupCode(ctx); ok {
		t.Fatal("the setup code outlived the password it was for")
	}

	// Forgetting the password ends every session: nothing is checked
	// against anything until a new one is chosen.
	must(t, s.ForgetPassword(ctx))
	if got, err := s.PasswordVerifier(ctx); err != nil || got != nil {
		t.Fatalf("the password outlived forgetting it: %x, %v", got, err)
	}
}

// A value that does not decode is an error, not "no password": the caller
// must not conclude that nobody has chosen one and hand out a setup code.
func TestADamagedPasswordOrSetupCodeIsAnErrorNotAnEmptyOne(t *testing.T) {
	s := open(t)
	must(t, s.SetState(ctx, passwordKey, "not base64!"))
	if _, err := s.PasswordVerifier(ctx); err == nil {
		t.Fatal("a verifier that is not base64 read as no password")
	}
	must(t, s.SetState(ctx, setupKey, "{"))
	if _, ok, err := s.SetupCode(ctx); err == nil || ok {
		t.Fatalf("a damaged setup code read as none: %v, %v", ok, err)
	}
}

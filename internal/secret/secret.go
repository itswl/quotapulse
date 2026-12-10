// Package secret keeps what must stay secret: credentials at rest, session
// cookies, API tokens.
//
// Everything hangs off one master key. It comes from QUOTAPULSE_SECRET when
// that is set, and otherwise from a key file created next to the database on
// first start. The key file means a stolen database backup is useless on its
// own; it does not protect against someone who can read the whole data
// directory, and nothing here pretends otherwise.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	keyFile = "secret.key"
	// sealedPrefix versions the ciphertext format.
	sealedPrefix = "v1:"
	// A passphrase is stretched once at startup. The salt is fixed because
	// the same passphrase must give the same key on every start, on any
	// machine the data directory is moved to.
	stretchSalt       = "quotapulse/master/v1"
	stretchIterations = 600_000
	// legacyStretchIterations is the count seals and password verifiers
	// from before the raise to stretchIterations were made with. A
	// passphrase-derived keyring keeps the legacy keys for reading them
	// (Open, CheckPassword); everything new is made with the current
	// count, and re-saved values migrate on their own.
	legacyStretchIterations = 200_000
)

// ErrUnreadable means a sealed value could not be opened: the master key is
// not the one it was sealed with.
var ErrUnreadable = errors.New("sealed with a different secret")

// Keyring holds the keys derived from the master key.
type Keyring struct {
	aead    cipher.AEAD
	session []byte
	// salt stretches the dashboard password (see Verifier).
	salt []byte
	// keyFile is where the master key was read from; empty when it came
	// from QUOTAPULSE_SECRET or was made for this process alone. created
	// says whether this process made the file.
	keyFile string
	created bool
	// legacyAEAD and legacySalt are the pre-raise-stretch keys, present
	// only on a passphrase-derived keyring: enough to open what was sealed
	// at the old cost and to check a password chosen then, never to seal
	// or sign sessions anew.
	legacyAEAD cipher.AEAD
	legacySalt []byte
}

// Load builds the keyring from a passphrase, or from the key file in dataDir
// when the passphrase is empty, creating the file if it does not exist.
// CreatedKeyFile then says so, which is what a caller needs to know before
// going on with a database that may hold credentials sealed with another key.
func Load(passphrase, dataDir string) (*Keyring, error) {
	if passphrase != "" {
		stretched, err := pbkdf2.Key(sha256.New, passphrase, []byte(stretchSalt), stretchIterations, 32)
		if err != nil {
			return nil, err
		}
		k, err := fromMaster(stretched)
		if err != nil {
			return nil, err
		}
		legacy, err := pbkdf2.Key(sha256.New, passphrase, []byte(stretchSalt), legacyStretchIterations, 32)
		if err != nil {
			return nil, err
		}
		old, err := fromMaster(legacy)
		if err != nil {
			return nil, err
		}
		k.legacyAEAD, k.legacySalt = old.aead, old.salt
		return k, nil
	}
	from := filepath.Join(dataDir, keyFile)
	key, created, err := loadOrCreateKeyFile(from)
	if err != nil {
		return nil, err
	}
	k, err := fromMaster(key)
	if err != nil {
		return nil, err
	}
	k.keyFile, k.created = from, created
	return k, nil
}

// LoadWithoutCreating is Load for a process that must not leave a key file
// behind: export, which reads a database whose key may be lost. With no
// passphrase and no key file it returns a keyring that is written nowhere;
// sealed values then come back as ErrUnreadable, which is what they are.
func LoadWithoutCreating(passphrase, dataDir string) (*Keyring, error) {
	if passphrase != "" {
		return Load(passphrase, dataDir)
	}
	if _, err := os.Stat(filepath.Join(dataDir, keyFile)); errors.Is(err, os.ErrNotExist) {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		return fromMaster(key)
	}
	return Load("", dataDir)
}

// KeyFile is the file the master key was read from, or "" when it came from
// QUOTAPULSE_SECRET or was made for this process alone. The backups leave it
// out on purpose (see the package comment), so whatever restores them needs
// it from elsewhere.
func (k *Keyring) KeyFile() string { return k.keyFile }

// CreatedKeyFile reports whether Load made the key file because there was
// none.
func (k *Keyring) CreatedKeyFile() bool { return k.created }

// FromPassphrase is Load without the file fallback; tests use it.
func FromPassphrase(passphrase string) *Keyring {
	k, err := Load(passphrase, "")
	if err != nil {
		panic(err) // unreachable with a non-empty passphrase
	}
	return k
}

func fromMaster(master []byte) (*Keyring, error) {
	derive := func(purpose string) ([]byte, error) {
		return hkdf.Key(sha256.New, master, nil, "quotapulse/"+purpose, 32)
	}
	dataKey, err := derive("data")
	if err != nil {
		return nil, err
	}
	sessionKey, err := derive("session")
	if err != nil {
		return nil, err
	}
	salt, err := derive("password")
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(dataKey)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Keyring{aead: aead, session: sessionKey, salt: salt}, nil
}

// loadOrCreateKeyFile reads the key file, or makes one when there is none;
// created says which.
func loadOrCreateKeyFile(path string) (key []byte, created bool, err error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		key, decodeErr := hex.DecodeString(strings.TrimSpace(string(raw)))
		if decodeErr != nil || len(key) != 32 {
			return nil, false, fmt.Errorf("%s is not a valid key file; restore it from a backup or set QUOTAPULSE_SECRET", path)
		}
		return key, false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, false, fmt.Errorf("read key file: %w", err)
	}
	key = make([]byte, 32)
	if _, err = rand.Read(key); err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, fmt.Errorf("create data directory: %w", err)
	}
	// O_EXCL: two processes starting at once must not each write their own key.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return loadOrCreateKeyFile(path)
		}
		return nil, false, fmt.Errorf("create key file: %w", err)
	}
	defer file.Close()
	if _, err := file.WriteString(hex.EncodeToString(key) + "\n"); err != nil {
		return nil, false, fmt.Errorf("write key file: %w", err)
	}
	return key, true, nil
}

// Seal encrypts a value for storage.
func (k *Keyring) Seal(plaintext []byte) ([]byte, error) {
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	sealed := k.aead.Seal(nonce, nonce, plaintext, nil)
	return []byte(sealedPrefix + base64.StdEncoding.EncodeToString(sealed)), nil
}

// Open decrypts a value sealed by Seal, or — on a passphrase-derived
// keyring — by its legacy-cost predecessor.
func (k *Keyring) Open(sealed []byte) ([]byte, error) {
	encoded, ok := strings.CutPrefix(string(sealed), sealedPrefix)
	if !ok {
		return nil, ErrUnreadable
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(raw) < k.aead.NonceSize() {
		return nil, ErrUnreadable
	}
	nonce, ciphertext := raw[:k.aead.NonceSize()], raw[k.aead.NonceSize():]
	if plaintext, err := k.aead.Open(nil, nonce, ciphertext, nil); err == nil {
		return plaintext, nil
	}
	if k.legacyAEAD != nil {
		if plaintext, err := k.legacyAEAD.Open(nil, nonce, ciphertext, nil); err == nil {
			return plaintext, nil
		}
	}
	return nil, ErrUnreadable
}

// SealJSON seals a value as JSON.
func (k *Keyring) SealJSON(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return k.Seal(raw)
}

// OpenJSON opens a value sealed by SealJSON.
func (k *Keyring) OpenJSON(sealed []byte, v any) error {
	raw, err := k.Open(sealed)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

// Session returns a signed session token that expires at the given time.
//
// The password's verifier is mixed into the signing key, so changing the
// password signs everyone out without keeping a list of sessions.
func (k *Keyring) Session(verifier []byte, expires time.Time) string {
	payload := make([]byte, 16)
	binary.BigEndian.PutUint64(payload, uint64(expires.Unix()))
	_, _ = rand.Read(payload[8:])
	body := base64.RawURLEncoding.EncodeToString(payload)
	return body + "." + base64.RawURLEncoding.EncodeToString(k.sign(verifier, body))
}

// CheckSession verifies a session token and returns when it expires. With no
// verifier — no password yet — no session is good.
func (k *Keyring) CheckSession(verifier []byte, token string, now time.Time) (time.Time, bool) {
	body, signature, ok := strings.Cut(token, ".")
	if !ok || len(verifier) == 0 {
		return time.Time{}, false
	}
	got, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil || !hmac.Equal(got, k.sign(verifier, body)) {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || len(payload) != 16 {
		return time.Time{}, false
	}
	expires := time.Unix(int64(binary.BigEndian.Uint64(payload)), 0)
	if !now.Before(expires) {
		return time.Time{}, false
	}
	return expires, true
}

func (k *Keyring) sign(verifier []byte, body string) []byte {
	key := hmac.New(sha256.New, k.session)
	key.Write(verifier)
	mac := hmac.New(sha256.New, key.Sum(nil))
	mac.Write([]byte(body))
	return mac.Sum(nil)
}

// Verifier is what the dashboard password is kept as, and what sessions and
// sign-ins are checked against: the password stretched as a passphrase is,
// with a salt of this install's own. Nothing is checked against anything
// cheaper, so even with the master key and a session cookie in hand, every
// guess at the password costs a stretch.
func (k *Keyring) Verifier(password string) []byte {
	return stretch(password, k.salt, stretchIterations)
}

func stretch(password string, salt []byte, iterations int) []byte {
	verifier, err := pbkdf2.Key(sha256.New, password, salt, iterations, 32)
	if err != nil {
		panic(err) // unreachable: SHA-256, a 32-byte salt and a 32-byte key are allowed everywhere
	}
	return verifier
}

// CheckPassword reports whether a guess at signing in is the password whose
// verifier is given. The guess is stretched as the password was and the two
// compared in constant time, so how long the answer takes says nothing about
// the password, not even its length, and every guess costs a stretch.
func (k *Keyring) CheckPassword(guess string, verifier []byte) bool {
	if len(verifier) == 0 {
		return false
	}
	if hmac.Equal(k.Verifier(guess), verifier) {
		return true
	}
	// A verifier stored before the stretch was raised, under the legacy
	// salt of a passphrase-derived keyring.
	return k.legacySalt != nil && hmac.Equal(stretch(guess, k.legacySalt, legacyStretchIterations), verifier)
}

// TokenPrefix marks an API token, so one can be recognised in a config file
// or a leaked log.
const TokenPrefix = "qp_"

var tokenEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// NewToken returns a fresh API token: 160 random bits.
func NewToken() string {
	raw := make([]byte, 20)
	_, _ = rand.Read(raw)
	return TokenPrefix + tokenEncoding.EncodeToString(raw)
}

// NewSetupCode returns a one-time code for choosing the password: 130 random
// bits, in lower-case letters and digits that survive being copied out of a
// log. Like a token, it is kept only as a hash.
func NewSetupCode() string {
	raw := make([]byte, 17)
	_, _ = rand.Read(raw)
	return tokenEncoding.EncodeToString(raw)[:26]
}

// HashToken is what is stored for a token. A token is random and long, so a
// plain hash is enough: there is nothing to brute-force.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Package auth is OIDC for the browser and device passwords for the readers
// (ADR 0010).
package auth

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strings"

	"code.abwesend.com/homelab/book-sync/internal/store"
)

// Alphabet for device passwords: lowercase letters only, so nothing needs a
// shift or symbol layer on an e-reader keyboard, without i, l and o, which
// are easy to misread. 12 of 23 letters is 54 bits, far beyond what an
// online guess against the server can reach (ADR 0010).
const alphabet = "abcdefghjkmnpqrstuvwxyz"

const passwordLength = 12

// NewDevicePassword returns a password like "kqmtxbwapvhc".
func NewDevicePassword() string {
	var sb strings.Builder
	b := make([]byte, 1)
	for sb.Len() < passwordLength {
		if _, err := rand.Read(b); err != nil {
			panic(err)
		}
		// Rejection sampling keeps every letter equally likely.
		if int(b[0]) < 256-256%len(alphabet) {
			sb.WriteByte(alphabet[int(b[0])%len(alphabet)])
		}
	}
	return sb.String()
}

// Digests returns the two stored digests for a password: SHA-256 of the
// password for HTTP Basic, and SHA-256 of its MD5 hex string for x-auth-key.
func Digests(password string) (pwDigest, md5Digest string) {
	pw := sha256.Sum256([]byte(password))
	m := md5.Sum([]byte(password))
	mh := sha256.Sum256([]byte(hex.EncodeToString(m[:])))
	return hex.EncodeToString(pw[:]), hex.EncodeToString(mh[:])
}

// Allowed is the optional username allow list from ALLOWED_USERS. Who may
// log in is decided by the identity provider (the application's group in
// Authentik); an empty list permits everyone it lets through. A non-empty
// list restricts further, which also cuts off a removed person's device
// passwords, since those are checked locally.
type Allowed map[string]bool

func ParseAllowed(s string) Allowed {
	a := Allowed{}
	for _, n := range strings.Split(s, ",") {
		if n = strings.TrimSpace(n); n != "" {
			a[n] = true
		}
	}
	return a
}

// Permits reports whether username may use the service.
func (a Allowed) Permits(username string) bool {
	return len(a) == 0 || a[username]
}

// Devices checks reader credentials against the device table.
type Devices struct {
	Store   *store.Store
	Allowed Allowed
}

// FromRequest extracts credentials: kosync's x-auth-user and x-auth-key
// (MD5 hex of the password), or HTTP Basic (plain password). It returns the
// user or nil.
func (d Devices) FromRequest(ctx context.Context, r *http.Request) *store.User {
	if u, key := r.Header.Get("x-auth-user"), r.Header.Get("x-auth-key"); u != "" && key != "" {
		if user := d.check(ctx, u, key, true); user != nil {
			return user
		}
	}
	if u, p, ok := r.BasicAuth(); ok {
		return d.check(ctx, u, p, false)
	}
	return nil
}

func (d Devices) check(ctx context.Context, username, secret string, secretIsMD5 bool) *store.User {
	if !d.Allowed.Permits(username) {
		return nil
	}
	user, err := d.Store.UserByName(ctx, username)
	if err != nil {
		return nil
	}
	digests, err := d.Store.DeviceDigests(ctx, user.ID)
	if err != nil {
		return nil
	}
	sum := sha256.Sum256([]byte(strings.ToLower(secret)))
	if !secretIsMD5 {
		sum = sha256.Sum256([]byte(secret))
	}
	want := hex.EncodeToString(sum[:])
	for _, dg := range digests {
		have := dg.PwDigest
		if secretIsMD5 {
			have = dg.Md5Digest
		}
		if subtle.ConstantTimeCompare([]byte(have), []byte(want)) == 1 {
			_ = d.Store.TouchDevice(ctx, dg.ID)
			return user
		}
	}
	return nil
}

// BasicChallenge answers 401 with the challenge readers expect.
func BasicChallenge(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="book-sync"`)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

// RandomToken is 32 bytes of randomness, URL-safe.
func RandomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

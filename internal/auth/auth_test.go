package auth

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"code.abwesend.com/homelab/book-sync/internal/store"
)

func TestDevicePasswordAndDigests(t *testing.T) {
	pw := NewDevicePassword()
	if len(pw) != 12 || strings.Trim(pw, alphabet) != "" {
		t.Fatalf("password %q", pw)
	}
	if NewDevicePassword() == pw {
		t.Fatal("two passwords equal")
	}
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	u, _ := st.EnsureUser(ctx, "ben")
	pd, md := Digests(pw)
	st.AddDevice(ctx, u.ID, "kobo", pd, md)
	d := Devices{Store: st, Allowed: ParseAllowed("ben, krissi")}

	// Basic with the plain password.
	r := httptest.NewRequest("GET", "/opds", nil)
	r.SetBasicAuth("ben", pw)
	if got := d.FromRequest(ctx, r); got == nil || got.Name != "ben" {
		t.Fatal("basic auth failed")
	}
	// kosync headers with the MD5 of the password.
	sum := md5.Sum([]byte(pw))
	r = httptest.NewRequest("GET", "/kosync/users/auth", nil)
	r.Header.Set("x-auth-user", "ben")
	r.Header.Set("x-auth-key", hex.EncodeToString(sum[:]))
	if got := d.FromRequest(ctx, r); got == nil {
		t.Fatal("x-auth failed")
	}
	// Wrong password, unknown user, user not allowed.
	r = httptest.NewRequest("GET", "/", nil)
	r.SetBasicAuth("ben", pw+"x")
	if d.FromRequest(ctx, r) != nil {
		t.Fatal("wrong password accepted")
	}
	r.SetBasicAuth("nobody", pw)
	if d.FromRequest(ctx, r) != nil {
		t.Fatal("unknown user accepted")
	}
	d.Allowed = ParseAllowed("krissi")
	r.SetBasicAuth("ben", pw)
	if d.FromRequest(ctx, r) != nil {
		t.Fatal("disallowed user accepted")
	}
	// No list: the identity provider decides who exists.
	d.Allowed = ParseAllowed("")
	if got := d.FromRequest(ctx, r); got == nil || got.Name != "ben" {
		t.Fatal("empty allow list rejected an existing user")
	}
}

func TestParseIDToken(t *testing.T) {
	payload := `{"iss":"https://auth.example/application/o/bs/","aud":"cid","exp":9999999999,"nonce":"n1","preferred_username":"ben","sub":"abc"}`
	tok := "eyJhbGciOiJSUzI1NiJ9." + b64(payload) + ".sig"
	c, err := parseIDToken(tok, "https://auth.example/application/o/bs/", "cid", "n1")
	if err != nil || c.PreferredUsername != "ben" {
		t.Fatalf("%v %+v", err, c)
	}
	for name, args := range map[string][3]string{
		"issuer": {"https://other/", "cid", "n1"},
		"aud":    {"https://auth.example/application/o/bs/", "other", "n1"},
		"nonce":  {"https://auth.example/application/o/bs/", "cid", "n2"},
	} {
		if _, err := parseIDToken(tok, args[0], args[1], args[2]); err == nil {
			t.Errorf("%s mismatch accepted", name)
		}
	}
	expired := "x." + b64(`{"iss":"i","aud":["cid","x"],"exp":1,"nonce":"n","preferred_username":"b"}`) + ".y"
	if _, err := parseIDToken(expired, "i", "cid", "n"); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("expired accepted: %v", err)
	}
	multi := "x." + b64(`{"iss":"i","aud":["cid","x"],"exp":9999999999,"nonce":"n","preferred_username":"b"}`) + ".y"
	if _, err := parseIDToken(multi, "i", "cid", "n"); err != nil {
		t.Errorf("audience array: %v", err)
	}
}

func b64(s string) string {
	const chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	var out strings.Builder
	b := []byte(s)
	for i := 0; i < len(b); i += 3 {
		var n uint32
		cnt := 0
		for j := 0; j < 3; j++ {
			n <<= 8
			if i+j < len(b) {
				n |= uint32(b[i+j])
				cnt++
			}
		}
		for j := 0; j <= cnt; j++ {
			out.WriteByte(chars[(n>>(18-6*j))&63])
		}
	}
	return out.String()
}

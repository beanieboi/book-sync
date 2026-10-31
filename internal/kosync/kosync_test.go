package kosync

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"code.abwesend.com/homelab/book-sync/internal/auth"
	"code.abwesend.com/homelab/book-sync/internal/store"
)

func TestProtocol(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	u, _ := st.EnsureUser(ctx, "ben")
	pw := auth.NewDevicePassword()
	pd, md := auth.Digests(pw)
	st.AddDevice(ctx, u.ID, "t", pd, md)
	id, _ := st.InsertBook(ctx, &store.Book{Title: "B", FileHash: strings.Repeat("a", 32), FileSize: 1})
	st.AddAlias(ctx, strings.Repeat("b", 32), id)
	mux := http.NewServeMux()
	(&Handler{Store: st, Devices: auth.Devices{Store: st, Allowed: auth.ParseAllowed("ben")}}).Mount(mux, "/kosync")
	sum := md5.Sum([]byte(pw))
	key := hex.EncodeToString(sum[:])

	do := func(method, path, body string, authed bool) (*httptest.ResponseRecorder, map[string]any) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if authed {
			r.Header.Set("x-auth-user", "ben")
			r.Header.Set("x-auth-key", key)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return w, out
	}

	w, _ := do("POST", "/kosync/users/create", `{"username":"x","password":"y"}`, false)
	if w.Code != 402 {
		t.Errorf("create: %d", w.Code)
	}
	w, _ = do("GET", "/kosync/users/auth", "", false)
	if w.Code != 401 {
		t.Errorf("unauthenticated auth: %d", w.Code)
	}
	w, out := do("GET", "/kosync/users/auth", "", true)
	if w.Code != 200 || out["username"] != "ben" || !strings.HasPrefix(w.Header().Get("Content-Type"), mediaType) {
		t.Errorf("auth: %d %v %s", w.Code, out, w.Header().Get("Content-Type"))
	}
	w, out = do("GET", "/kosync/syncs/progress/"+strings.Repeat("a", 32), "", true)
	if w.Code != 200 || len(out) != 0 {
		t.Errorf("empty progress: %d %v", w.Code, out)
	}
	w, out = do("PUT", "/kosync/syncs/progress", `{"document":"`+strings.Repeat("a", 32)+`","progress":"/body/p[1]","percentage":0.5,"device":"d","device_id":"D","metadata":{"title":"ignored"}}`, true)
	if w.Code != 200 || out["timestamp"] == nil {
		t.Errorf("put: %d %v", w.Code, out)
	}
	w, out = do("GET", "/kosync/syncs/progress/"+strings.Repeat("b", 32)+"?position_kinds=locator,percentage", "", true)
	if w.Code != 200 || out["progress"] != "/body/p[1]" || out["percentage"] != 0.5 || out["document"] != strings.Repeat("b", 32) {
		t.Errorf("get via alias: %d %v", w.Code, out)
	}
	w, _ = do("PUT", "/kosync/syncs/progress", `{"document":"x","progress":"p","percentage":1.5}`, true)
	if w.Code != 400 {
		t.Errorf("percentage > 1 accepted: %d", w.Code)
	}
	w, _ = do("PUT", "/kosync/syncs/progress", `not json`, true)
	if w.Code != 400 {
		t.Errorf("bad json accepted: %d", w.Code)
	}
	// Basic auth works too (CrossPoint sends both).
	r := httptest.NewRequest("GET", "/kosync/users/auth", nil)
	r.SetBasicAuth("ben", pw)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	if rec.Code != 200 {
		t.Errorf("basic: %d", rec.Code)
	}
}

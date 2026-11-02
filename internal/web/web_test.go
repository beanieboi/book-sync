package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"code.abwesend.com/homelab/book-sync/internal/auth"
	"code.abwesend.com/homelab/book-sync/internal/library"
	"code.abwesend.com/homelab/book-sync/internal/meta"
	"code.abwesend.com/homelab/book-sync/internal/store"
)

// TestPagesRender runs the development-mode server through every page so a
// template error fails CI rather than a request.
func TestPagesRender(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	lib, err := library.New(dir, st)
	if err != nil {
		t.Fatal(err)
	}
	idx := 1.0
	id, _ := st.InsertBook(ctx, &store.Book{Title: "A Book", Authors: []string{"Some One"}, Series: "S", SeriesIndex: &idx, Description: "d", FileHash: "h", FileSize: 1024, Identifiers: map[string]string{"amazon": "X"}})
	s := &Server{Store: st, Library: lib, Lookup: meta.Lookup{}, OIDC: &auth.OIDC{}, Allowed: auth.Allowed{}, DevUser: "ben"}
	h := s.Handler()
	jar := map[string]string{}

	do := func(method, path string, form url.Values) *httptest.ResponseRecorder {
		var r *http.Request
		if form != nil {
			r = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			r = httptest.NewRequest(method, path, nil)
		}
		for k, v := range jar {
			r.AddCookie(&http.Cookie{Name: k, Value: v})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		for _, c := range w.Result().Cookies() {
			if c.MaxAge < 0 {
				delete(jar, c.Name)
			} else {
				jar[c.Name] = c.Value
			}
		}
		return w
	}

	// First request creates the dev session and redirects.
	if w := do("GET", "/", nil); w.Code != 303 || jar[sessionCookie] == "" {
		t.Fatalf("dev login: %d %v", w.Code, jar)
	}
	u, _ := st.UserByName(ctx, "ben")
	st.AddAlias(ctx, "h", id)
	st.PutClippings(ctx, u.ID, "h", []store.Clipping{{ID: "c", Text: "a <quote>", Chapter: "Ch"}})
	st.PutProgress(ctx, u.ID, store.Progress{Document: "unknown", Progress: "/x", Percentage: 0.1, Device: "d", Meta: &store.DocumentMeta{Title: "Sideloaded"}})
	if w := do("GET", "/books/1", nil); !strings.Contains(w.Body.String(), "a &lt;quote&gt;") {
		t.Errorf("clipping not on the book page")
	}
	if w := do("GET", "/devices", nil); !strings.Contains(w.Body.String(), "Sideloaded") {
		t.Errorf("unmatched title not on the devices page")
	}
	for _, p := range []string{"/", "/?q=book", "/?status=unread", "/?shelf=1", "/?author=Some+One", "/upload", "/devices", "/books/1", "/books/1/edit"} {
		w := do("GET", p, nil)
		if w.Code != 200 {
			t.Errorf("GET %s: %d %s", p, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "<no value>") {
			t.Errorf("GET %s renders <no value>", p)
		}
	}
	if w := do("GET", "/books/999", nil); w.Code != 404 {
		t.Errorf("missing book: %d", w.Code)
	}

	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(do("GET", "/devices", nil).Body.String())
	if csrf == nil {
		t.Fatal("no csrf token in page")
	}
	// CSRF enforced.
	if w := do("POST", "/devices", url.Values{"csrf": {"wrong"}, "label": {"x"}}); w.Code != 403 {
		t.Errorf("bad csrf: %d", w.Code)
	}
	// Device created, password shown once.
	if w := do("POST", "/devices", url.Values{"csrf": {csrf[1]}, "label": {"Kobo"}}); w.Code != 303 {
		t.Errorf("add device: %d", w.Code)
	}
	body := do("GET", "/devices", nil).Body.String()
	if !strings.Contains(body, "shown once") || !regexp.MustCompile(`<code>[a-z]{12}</code>`).MatchString(body) {
		t.Errorf("password not shown: %s", body)
	}
	if strings.Contains(do("GET", "/devices", nil).Body.String(), "shown once") {
		t.Error("password shown twice")
	}
	// Status, shelf, edit.
	do("POST", "/books/1/status", url.Values{"csrf": {csrf[1]}, "status": {"finished"}})
	do("POST", "/books/1/shelf", url.Values{"csrf": {csrf[1]}, "action": {"add"}})
	body = do("GET", "/books/1", nil).Body.String()
	if !strings.Contains(body, `badge finished">finished`) || !strings.Contains(body, "on shelf") {
		t.Errorf("status/shelf not rendered: %s", body)
	}
	if w := do("POST", "/books/1/edit", url.Values{"csrf": {csrf[1]}, "title": {"Renamed"}, "authors": {"A\nB"}, "series_index": {"2,5"}, "isbn": {"978-0-441-17271-9"}}); w.Code != 303 {
		t.Errorf("edit: %d %s", w.Code, w.Body.String())
	}
	b, _ := st.Book(ctx, id)
	if b.Title != "Renamed" || len(b.Authors) != 2 || b.SeriesIndex == nil || *b.SeriesIndex != 2.5 || b.ISBN != "9780441172719" {
		t.Errorf("edit saved %+v", b)
	}
	// Logout ends the session; the next GET logs the dev user in again.
	do("POST", "/logout", url.Values{"csrf": {csrf[1]}})
	if jar[sessionCookie] != "" {
		t.Error("session cookie not cleared")
	}
}

func TestDownloadName(t *testing.T) {
	b := &store.Book{Title: `Who: A/B "C"`, Authors: []string{"Zoë Q"}}
	if got := downloadName(b); got != "Zoë Q - Who_ A_B _C_.epub" {
		t.Errorf("%q", got)
	}
}

func TestLoginWithoutOIDC(t *testing.T) {
	st, _ := store.Open(filepath.Join(t.TempDir(), "t.db"))
	defer st.Close()
	s := &Server{Store: st, OIDC: &auth.OIDC{}, Allowed: auth.Allowed{}}
	h := s.Handler()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 303 || !strings.HasPrefix(w.Header().Get("Location"), "/login") {
		t.Fatalf("anonymous: %d %s", w.Code, w.Header().Get("Location"))
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/login", nil))
	if w.Code != 503 {
		t.Fatalf("login without issuer: %d", w.Code)
	}
}

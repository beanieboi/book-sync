package opds

import (
	"context"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"code.abwesend.com/homelab/book-sync/internal/auth"
	"code.abwesend.com/homelab/book-sync/internal/store"
)

func setup(t *testing.T) (*http.ServeMux, string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	u, _ := st.EnsureUser(ctx, "ben")
	pw := auth.NewDevicePassword()
	pd, md := auth.Digests(pw)
	st.AddDevice(ctx, u.ID, "t", pd, md)
	for i, title := range []string{"Alpha", "Beta", "Gamma"} {
		id, _ := st.InsertBook(ctx, &store.Book{Title: title, Authors: []string{"Author " + title}, FileHash: title, FileSize: 1, HasCover: i == 0, HasThumb: i == 0})
		if i == 1 {
			st.SetShelf(ctx, u.ID, id, true)
		}
	}
	mux := http.NewServeMux()
	h := &Handler{Store: st, Devices: auth.Devices{Store: st, Allowed: auth.ParseAllowed("ben")}, Files: http.NotFoundHandler()}
	h.Mount(mux)
	return mux, pw
}

func get(mux *http.ServeMux, path, user, pw string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	r.Host = "books.example"
	r.Header.Set("X-Forwarded-Proto", "https")
	if user != "" {
		r.SetBasicAuth(user, pw)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

// parse decodes a feed into a fresh value; xml.Unmarshal appends to slices.
func parse(t *testing.T, w *httptest.ResponseRecorder) feed {
	t.Helper()
	var f feed
	if err := xml.Unmarshal(w.Body.Bytes(), &f); err != nil {
		t.Fatalf("not XML: %v\n%s", err, w.Body.String())
	}
	return f
}

func TestChallengeAndFeeds(t *testing.T) {
	mux, pw := setup(t)
	w := get(mux, "/opds", "", "")
	if w.Code != 401 || !strings.HasPrefix(w.Header().Get("WWW-Authenticate"), "Basic") {
		t.Fatalf("no challenge: %d %q", w.Code, w.Header().Get("WWW-Authenticate"))
	}
	w = get(mux, "/opds", "ben", pw)
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "kind=navigation") {
		t.Fatalf("root: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	f := parse(t, w)
	if len(f.Entries) != 7 || !strings.HasPrefix(f.Entries[0].Links[0].Href, "https://books.example/opds/") {
		t.Fatalf("root entries %d, href %q", len(f.Entries), f.Entries[0].Links[0].Href)
	}
	if w.Header().Get("Cache-Control") != "private, no-cache" {
		t.Error("per-user feeds must not be cached")
	}
	// E-reader clients want a complete body with its length, never chunked.
	if w.Header().Get("Content-Length") != strconv.Itoa(w.Body.Len()) {
		t.Errorf("Content-Length %q for %d bytes", w.Header().Get("Content-Length"), w.Body.Len())
	}

	w = get(mux, "/opds/all", "ben", pw)
	f = parse(t, w)
	if len(f.Entries) != 3 || f.Entries[0].Title != "Alpha" {
		t.Fatalf("all: %d entries, first %q", len(f.Entries), f.Entries[0].Title)
	}
	var acq, img, thumb int
	for _, l := range f.Entries[0].Links {
		switch l.Rel {
		case relAcq:
			acq++
			if l.Type != "application/epub+zip" || l.Href != "https://books.example/opds/books/1/file" {
				t.Errorf("acquisition link %+v", l)
			}
		case relImage:
			img++
		case relThumb:
			thumb++
		}
	}
	if acq != 1 || img != 1 || thumb != 1 {
		t.Errorf("links on a book with cover: acq %d img %d thumb %d", acq, img, thumb)
	}
	if len(f.Entries[1].Links) != 1 {
		t.Errorf("book without cover must only have the acquisition link: %+v", f.Entries[1].Links)
	}

	w = get(mux, "/opds/shelf", "ben", pw)
	f = parse(t, w)
	if len(f.Entries) != 1 || f.Entries[0].Title != "Beta" {
		t.Fatalf("shelf: %+v", f.Entries)
	}
	w = get(mux, "/opds/search?q=gam", "ben", pw)
	f = parse(t, w)
	if len(f.Entries) != 1 || f.Entries[0].Title != "Gamma" {
		t.Fatalf("search: %+v", f.Entries)
	}
	w = get(mux, "/opds/search.xml", "ben", pw)
	if !strings.Contains(w.Body.String(), `template="https://books.example/opds/search?q={searchTerms}"`) {
		t.Errorf("opensearch: %s", w.Body.String())
	}
	w = get(mux, "/opds/author?name=Author+Beta", "ben", pw)
	f = parse(t, w)
	if len(f.Entries) != 1 {
		t.Fatalf("author: %+v", f.Entries)
	}
}

func TestPagination(t *testing.T) {
	ctx := context.Background()
	st, _ := store.Open(filepath.Join(t.TempDir(), "t.db"))
	defer st.Close()
	u, _ := st.EnsureUser(ctx, "ben")
	pw := auth.NewDevicePassword()
	pd, md := auth.Digests(pw)
	st.AddDevice(ctx, u.ID, "t", pd, md)
	for i := 0; i < PageSize+1; i++ {
		st.InsertBook(ctx, &store.Book{Title: "B", FileHash: string(rune('a'+i%26)) + string(rune('a'+i/26)), FileSize: 1})
	}
	mux := http.NewServeMux()
	(&Handler{Store: st, Devices: auth.Devices{Store: st, Allowed: auth.ParseAllowed("ben")}, Files: http.NotFoundHandler()}).Mount(mux)
	w := get(mux, "/opds/recent", "ben", pw)
	f := parse(t, w)
	if len(f.Entries) != PageSize {
		t.Fatalf("page 1 has %d entries", len(f.Entries))
	}
	rels := map[string]string{}
	for _, l := range f.Links {
		rels[l.Rel] = l.Href
	}
	if rels["next"] != "https://books.example/opds/recent?page=2" || rels["last"] == "" || rels["previous"] != "" {
		t.Fatalf("page 1 links %v", rels)
	}
	w = get(mux, "/opds/recent?page=2", "ben", pw)
	f = parse(t, w)
	rels = map[string]string{}
	for _, l := range f.Links {
		rels[l.Rel] = l.Href
	}
	if len(f.Entries) != 1 || rels["previous"] == "" || rels["first"] == "" || rels["next"] != "" {
		t.Fatalf("page 2: %d entries, links %v", len(f.Entries), rels)
	}
}

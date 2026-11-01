// Package opds serves the OPDS 1.2 catalog (ADR 0009): Atom feeds behind
// HTTP Basic with a device password, per-user shelf and status feeds.
package opds

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"code.abwesend.com/homelab/book-sync/internal/auth"
	"code.abwesend.com/homelab/book-sync/internal/store"
)

const (
	PageSize = 25

	typeNav  = "application/atom+xml;profile=opds-catalog;kind=navigation"
	typeAcq  = "application/atom+xml;profile=opds-catalog;kind=acquisition"
	typeOS   = "application/opensearchdescription+xml"
	relAcq   = "http://opds-spec.org/acquisition"
	relImage = "http://opds-spec.org/image"
	relThumb = "http://opds-spec.org/image/thumbnail"
)

type Handler struct {
	Store   *store.Store
	Devices auth.Devices
	// Files serves /books/{id}/file, /cover and /thumb for an authenticated
	// request; the web package owns the file paths.
	Files http.Handler
}

func (h *Handler) Mount(mux *http.ServeMux) {
	mux.HandleFunc("GET /opds", h.authed(h.root))
	mux.HandleFunc("GET /opds/{$}", h.authed(h.root))
	mux.HandleFunc("GET /opds/search.xml", h.authed(h.openSearch))
	mux.HandleFunc("GET /opds/search", h.authed(h.list("search")))
	mux.HandleFunc("GET /opds/recent", h.authed(h.list("recent")))
	mux.HandleFunc("GET /opds/all", h.authed(h.list("all")))
	mux.HandleFunc("GET /opds/shelf", h.authed(h.list("shelf")))
	mux.HandleFunc("GET /opds/reading", h.authed(h.list("reading")))
	mux.HandleFunc("GET /opds/unread", h.authed(h.list("unread")))
	mux.HandleFunc("GET /opds/finished", h.authed(h.list("finished")))
	mux.HandleFunc("GET /opds/authors", h.authed(h.authors))
	mux.HandleFunc("GET /opds/author", h.authed(h.list("author")))
	mux.HandleFunc("GET /opds/books/{id}/{what}", h.authed(func(w http.ResponseWriter, r *http.Request, u *store.User) {
		h.Files.ServeHTTP(w, r)
	}))
}

func (h *Handler) authed(next func(http.ResponseWriter, *http.Request, *store.User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := h.Devices.FromRequest(r.Context(), r)
		if u == nil {
			auth.BasicChallenge(w)
			return
		}
		w.Header().Set("Cache-Control", "private, no-cache")
		next(w, r, u)
	}
}

// ---- Atom types -----------------------------------------------------------

type feed struct {
	XMLName xml.Name `xml:"feed"`
	Xmlns   string   `xml:"xmlns,attr"`
	DC      string   `xml:"xmlns:dc,attr"`
	OPDS    string   `xml:"xmlns:opds,attr"`
	ID      string   `xml:"id"`
	Title   string   `xml:"title"`
	Updated string   `xml:"updated"`
	Author  *person  `xml:"author,omitempty"`
	Links   []link   `xml:"link"`
	Entries []entry  `xml:"entry"`
}

type person struct {
	Name string `xml:"name"`
}

type link struct {
	Rel   string `xml:"rel,attr,omitempty"`
	Href  string `xml:"href,attr"`
	Type  string `xml:"type,attr,omitempty"`
	Title string `xml:"title,attr,omitempty"`
}

type entry struct {
	ID         string   `xml:"id"`
	Title      string   `xml:"title"`
	Updated    string   `xml:"updated"`
	Authors    []person `xml:"author"`
	Language   string   `xml:"dc:language,omitempty"`
	Publisher  string   `xml:"dc:publisher,omitempty"`
	Issued     string   `xml:"dc:issued,omitempty"`
	Identifier string   `xml:"dc:identifier,omitempty"`
	Content    *content `xml:"content,omitempty"`
	Summary    string   `xml:"summary,omitempty"`
	Links      []link   `xml:"link"`
}

type content struct {
	Type string `xml:"type,attr"`
	Text string `xml:",chardata"`
}

func newFeed(id, title string) *feed {
	return &feed{
		Xmlns:   "http://www.w3.org/2005/Atom",
		DC:      "http://purl.org/dc/terms/",
		OPDS:    "http://opds-spec.org/2010/catalog",
		ID:      id,
		Title:   title,
		Updated: time.Now().UTC().Format(time.RFC3339),
		Author:  &person{Name: "book-sync"},
	}
}

// baseURL is the external origin, from the ingress headers (runtime ADR 0007)
// or the request. Links are absolute because both readers resolve some of
// them, such as OpenSearch templates, against their own idea of a base.
func baseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	return scheme + "://" + host
}

func absolutize(f *feed, base string) {
	for i := range f.Links {
		f.Links[i].Href = base + f.Links[i].Href
	}
	for i := range f.Entries {
		for j := range f.Entries[i].Links {
			f.Entries[i].Links[j].Href = base + f.Entries[i].Links[j].Href
		}
	}
}

// write sends the document in one piece with a Content-Length. E-reader HTTP
// clients cope badly with chunked transfer encoding, which Go would use for a
// feed streamed past its buffer; a complete body also lets the device show
// progress and detect a short read. Feeds are at most a page of entries, so
// buffering is cheap, and no indentation keeps them small.
func write(w http.ResponseWriter, contentType string, v any) {
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	if err := xml.NewEncoder(&buf).Encode(v); err != nil {
		log.Printf("opds: encode: %v", err)
		http.Error(w, "feed encoding failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", contentType+";charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	w.Write(buf.Bytes())
}

// ---- feeds ----------------------------------------------------------------

func (h *Handler) root(w http.ResponseWriter, r *http.Request, u *store.User) {
	f := newFeed("urn:book-sync:root", "book-sync")
	f.Links = []link{
		{Rel: "self", Href: "/opds", Type: typeNav},
		{Rel: "start", Href: "/opds", Type: typeNav},
		{Rel: "search", Href: "/opds/search.xml", Type: typeOS},
	}
	nav := func(id, title, href, summary string) entry {
		return entry{
			ID: "urn:book-sync:" + id, Title: title, Updated: f.Updated,
			Content: &content{Type: "text", Text: summary},
			Links:   []link{{Rel: "subsection", Href: href, Type: typeAcq}},
		}
	}
	f.Entries = []entry{
		nav("recent", "Recent", "/opds/recent", "Newest books first"),
		nav("shelf", "Shelf", "/opds/shelf", "Your shelf"),
		nav("reading", "Reading", "/opds/reading", "Books you are reading"),
		nav("unread", "Unread", "/opds/unread", "Books you have not started"),
		nav("finished", "Finished", "/opds/finished", "Books you have finished"),
		nav("all", "All books", "/opds/all", "Everything, by title"),
	}
	authors := nav("authors", "Authors", "/opds/authors", "Browse by author")
	authors.Links[0].Type = typeNav
	f.Entries = append(f.Entries, authors)
	absolutize(f, baseURL(r))
	write(w, typeNav, f)
}

func (h *Handler) openSearch(w http.ResponseWriter, r *http.Request, u *store.User) {
	type osd struct {
		XMLName     xml.Name `xml:"OpenSearchDescription"`
		Xmlns       string   `xml:"xmlns,attr"`
		ShortName   string   `xml:"ShortName"`
		Description string   `xml:"Description"`
		URL         struct {
			Type     string `xml:"type,attr"`
			Template string `xml:"template,attr"`
		} `xml:"Url"`
	}
	d := osd{Xmlns: "http://a9.com/-/spec/opensearch/1.1/", ShortName: "book-sync", Description: "Search by title or author"}
	d.URL.Type = typeAcq
	d.URL.Template = baseURL(r) + "/opds/search?q={searchTerms}"
	write(w, typeOS, d)
}

func (h *Handler) authors(w http.ResponseWriter, r *http.Request, u *store.User) {
	as, err := h.Store.Authors(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	f := newFeed("urn:book-sync:authors", "Authors")
	f.Links = []link{{Rel: "self", Href: "/opds/authors", Type: typeNav}, {Rel: "start", Href: "/opds", Type: typeNav}}
	for _, a := range as {
		f.Entries = append(f.Entries, entry{
			ID: "urn:book-sync:author:" + url.QueryEscape(a.Name), Title: a.Name, Updated: f.Updated,
			Content: &content{Type: "text", Text: fmt.Sprintf("%d books", a.Count)},
			Links:   []link{{Rel: "subsection", Href: "/opds/author?name=" + url.QueryEscape(a.Name), Type: typeAcq}},
		})
	}
	absolutize(f, baseURL(r))
	write(w, typeNav, f)
}

func (h *Handler) list(kind string) func(http.ResponseWriter, *http.Request, *store.User) {
	return func(w http.ResponseWriter, r *http.Request, u *store.User) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page < 1 {
			page = 1
		}
		q := store.ListQuery{UserID: u.ID, Limit: PageSize, Offset: (page - 1) * PageSize}
		title := "Recent"
		switch kind {
		case "all":
			q.OrderBy, title = "title", "All books"
		case "shelf":
			q.Shelf, q.OrderBy, title = true, "title", "Shelf"
		case "reading", "unread", "finished":
			q.Status, q.OrderBy, title = kind, "title", strings.ToUpper(kind[:1])+kind[1:]
		case "author":
			q.Author, q.OrderBy = r.URL.Query().Get("name"), "title"
			title = q.Author
		case "search":
			q.Search, q.OrderBy = strings.TrimSpace(r.URL.Query().Get("q")), "title"
			title = "Search: " + q.Search
			if q.Search == "" {
				http.Error(w, "q is required", http.StatusBadRequest)
				return
			}
		}
		books, total, err := h.Store.ListBooks(r.Context(), q)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		f := newFeed("urn:book-sync:"+kind, title)
		self := r.URL.Path
		if r.URL.RawQuery != "" {
			self += "?" + r.URL.RawQuery
		}
		f.Links = []link{{Rel: "self", Href: self, Type: typeAcq}, {Rel: "start", Href: "/opds", Type: typeNav}}
		last := (total + PageSize - 1) / PageSize
		if last < 1 {
			last = 1
		}
		pageHref := func(p int) string {
			v := r.URL.Query()
			v.Set("page", strconv.Itoa(p))
			return r.URL.Path + "?" + v.Encode()
		}
		if page > 1 {
			f.Links = append(f.Links, link{Rel: "first", Href: pageHref(1), Type: typeAcq}, link{Rel: "previous", Href: pageHref(page - 1), Type: typeAcq})
		}
		if page < last {
			f.Links = append(f.Links, link{Rel: "next", Href: pageHref(page + 1), Type: typeAcq}, link{Rel: "last", Href: pageHref(last), Type: typeAcq})
		}
		for _, b := range books {
			f.Entries = append(f.Entries, bookEntry(b))
		}
		absolutize(f, baseURL(r))
		write(w, typeAcq, f)
	}
}

func bookEntry(b *store.Book) entry {
	e := entry{
		ID:        fmt.Sprintf("urn:book-sync:book:%d", b.ID),
		Title:     b.Title,
		Updated:   b.Updated.UTC().Format(time.RFC3339),
		Language:  b.Language,
		Publisher: b.Publisher,
		Issued:    b.PubDate,
	}
	if b.ISBN != "" {
		e.Identifier = "urn:isbn:" + b.ISBN
	}
	for _, a := range b.Authors {
		e.Authors = append(e.Authors, person{Name: a})
	}
	if b.Description != "" {
		e.Content = &content{Type: "text", Text: b.Description}
	}
	if b.Series != "" {
		s := b.Series
		if b.SeriesIndex != nil {
			s = fmt.Sprintf("%s #%g", s, *b.SeriesIndex)
		}
		e.Summary = s
	}
	base := fmt.Sprintf("/opds/books/%d/", b.ID)
	e.Links = []link{{Rel: relAcq, Href: base + "file", Type: "application/epub+zip"}}
	if b.HasCover {
		e.Links = append(e.Links, link{Rel: relImage, Href: base + "cover", Type: "image/jpeg"})
	}
	if b.HasThumb {
		e.Links = append(e.Links, link{Rel: relThumb, Href: base + "thumb", Type: "image/jpeg"})
	}
	return e
}

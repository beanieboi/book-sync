package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"

	"code.abwesend.com/homelab/book-sync/internal/auth"
	"code.abwesend.com/homelab/book-sync/internal/epub"
	"code.abwesend.com/homelab/book-sync/internal/img"
	"code.abwesend.com/homelab/book-sync/internal/library"
	"code.abwesend.com/homelab/book-sync/internal/meta"
	"code.abwesend.com/homelab/book-sync/internal/store"
)

const pageSize = 48

// ---- library and book -----------------------------------------------------

type libraryData struct {
	Books                []*store.Book
	Total, Page, Pages   int
	Query, Status, Shelf string
	Author               string
}

func (s *Server) library(w http.ResponseWriter, r *http.Request) {
	u := user(r)
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	lq := store.ListQuery{UserID: u.ID, Search: strings.TrimSpace(q.Get("q")), Status: q.Get("status"), Shelf: q.Get("shelf") == "1", Author: q.Get("author"), Limit: pageSize, Offset: (page - 1) * pageSize}
	switch lq.Status {
	case "", store.StatusUnread, store.StatusReading, store.StatusFinished:
	default:
		lq.Status = ""
	}
	// Browsing shows what was read last on top; a search or author page is
	// a list to scan, so it is alphabetical.
	lq.OrderBy = "activity"
	if lq.Search != "" || lq.Author != "" {
		lq.OrderBy = "title"
	}
	books, total, err := s.Store.ListBooks(r.Context(), lq)
	if err != nil {
		s.fail(w, err)
		return
	}
	d := libraryData{Books: books, Total: total, Page: page, Pages: (total + pageSize - 1) / pageSize, Query: lq.Search, Status: lq.Status, Author: lq.Author}
	if lq.Shelf {
		d.Shelf = "1"
	}
	s.render(w, r, "library.html", d)
}

func (s *Server) bookFromPath(w http.ResponseWriter, r *http.Request) (*store.Book, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return nil, false
	}
	b, err := s.Store.BookForUser(r.Context(), id, user(r).ID)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return nil, false
	}
	if err != nil {
		s.fail(w, err)
		return nil, false
	}
	return b, true
}

func (s *Server) book(w http.ResponseWriter, r *http.Request) {
	b, ok := s.bookFromPath(w, r)
	if !ok {
		return
	}
	var err error
	if b.Clippings, err = s.Store.BookClippings(r.Context(), user(r).ID, b.ID); err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, "book.html", b)
}

// file serves the EPUB, cover or thumbnail of a book; shared with OPDS,
// which has already authenticated the request.
func (s *Server) file(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	b, err := s.Store.Book(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	switch r.PathValue("what") {
	case "file":
		f, err := os.Open(s.Library.BookPath(id))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		fi, _ := f.Stat()
		name := downloadName(b)
		w.Header().Set("Content-Type", "application/epub+zip")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		w.Header().Set("ETag", `"`+b.FileHash+`"`)
		http.ServeContent(w, r, name, fi.ModTime(), f)
	case "cover":
		w.Header().Set("Cache-Control", "private, max-age=3600")
		http.ServeFile(w, r, s.Library.CoverPath(id))
	case "thumb":
		w.Header().Set("Cache-Control", "private, max-age=3600")
		http.ServeFile(w, r, s.Library.ThumbPath(id))
	default:
		http.NotFound(w, r)
	}
}

// FileHandler is the file route for the OPDS package.
func (s *Server) FileHandler() http.Handler { return http.HandlerFunc(s.file) }

// downloadName is "Author - Title.epub", kept to what readers' filesystems
// accept.
func downloadName(b *store.Book) string {
	name := b.Title
	if len(b.Authors) > 0 {
		name = b.Authors[0] + " - " + name
	}
	clean := strings.Map(func(r rune) rune {
		if strings.ContainsRune(`/\:*?"<>|`, r) || r < 32 {
			return '_'
		}
		return r
	}, name)
	if len(clean) > 120 {
		clean = clean[:120]
	}
	return strings.TrimSpace(clean) + ".epub"
}

func (s *Server) setStatus(w http.ResponseWriter, r *http.Request) {
	b, ok := s.bookFromPath(w, r)
	if !ok {
		return
	}
	if err := s.Store.SetStatus(r.Context(), user(r).ID, b.ID, r.FormValue("status")); err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, back(r, fmt.Sprintf("/books/%d", b.ID)), http.StatusSeeOther)
}

func (s *Server) setShelf(w http.ResponseWriter, r *http.Request) {
	b, ok := s.bookFromPath(w, r)
	if !ok {
		return
	}
	if err := s.Store.SetShelf(r.Context(), user(r).ID, b.ID, r.FormValue("action") == "add"); err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, back(r, fmt.Sprintf("/books/%d", b.ID)), http.StatusSeeOther)
}

func (s *Server) deleteBook(w http.ResponseWriter, r *http.Request) {
	b, ok := s.bookFromPath(w, r)
	if !ok {
		return
	}
	if err := s.Library.Delete(r.Context(), b.ID); err != nil {
		s.fail(w, err)
		return
	}
	flash(w, "Deleted "+b.Title)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func back(r *http.Request, fallback string) string {
	if n := r.FormValue("next"); strings.HasPrefix(n, "/") && !strings.HasPrefix(n, "//") {
		return n
	}
	return fallback
}

// ---- edit -------------------------------------------------------------------

type editData struct {
	Book       *store.Book
	Form       epub.Metadata
	Candidates []meta.Candidate
	Errors     map[string]string
	Searched   bool
}

func (s *Server) editForm(w http.ResponseWriter, r *http.Request) {
	b, ok := s.bookFromPath(w, r)
	if !ok {
		return
	}
	s.render(w, r, "edit.html", editData{Book: b, Form: bookMeta(b)})
}

func bookMeta(b *store.Book) epub.Metadata {
	return epub.Metadata{Title: b.Title, Authors: b.Authors, Series: b.Series, SeriesIndex: b.SeriesIndex, Publisher: b.Publisher, PubDate: b.PubDate, Language: b.Language, ISBN: b.ISBN, Description: b.Description, Identifiers: b.Identifiers}
}

func (s *Server) editLookup(w http.ResponseWriter, r *http.Request) {
	b, ok := s.bookFromPath(w, r)
	if !ok {
		return
	}
	form := metaFromForm(r)
	q := meta.Query{ISBN: form.ISBN, Title: form.Title, Language: form.Language}
	if len(form.Authors) > 0 {
		q.Author = form.Authors[0]
	}
	if r.FormValue("ignore_isbn") == "1" {
		q.ISBN = ""
	}
	res := s.Lookup.Run(r.Context(), q)
	s.render(w, r, "edit.html", editData{Book: b, Form: form, Candidates: res.Candidates, Errors: res.Errors, Searched: true})
}

func (s *Server) editSave(w http.ResponseWriter, r *http.Request) {
	b, ok := s.bookFromPath(w, r)
	if !ok {
		return
	}
	m := metaFromForm(r)
	if m.Title == "" {
		flash(w, "A title is required")
		http.Redirect(w, r, fmt.Sprintf("/books/%d/edit", b.ID), http.StatusSeeOther)
		return
	}
	b.Title, b.Authors, b.Series, b.SeriesIndex = m.Title, m.Authors, m.Series, m.SeriesIndex
	b.Publisher, b.PubDate, b.Language, b.ISBN, b.Description = m.Publisher, m.PubDate, m.Language, m.ISBN, m.Description
	if err := s.Store.UpdateBook(r.Context(), b); err != nil {
		s.fail(w, err)
		return
	}
	if jpg, err := coverFromForm(r); err != nil {
		flash(w, "Saved, but the cover was not usable: "+err.Error())
	} else if jpg != nil {
		if err := s.Library.SetCover(r.Context(), b.ID, jpg); err != nil {
			s.fail(w, err)
			return
		}
	}
	http.Redirect(w, r, fmt.Sprintf("/books/%d", b.ID), http.StatusSeeOther)
}

// coverFromForm returns a JPEG from either the uploaded file or cover_url.
func coverFromForm(r *http.Request) ([]byte, error) {
	if f, _, err := r.FormFile("cover"); err == nil {
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, 20<<20))
		if err != nil {
			return nil, err
		}
		if len(data) == 0 {
			return nil, nil
		}
		return img.ToJPEG(bytes.NewReader(data))
	}
	if u := strings.TrimSpace(r.FormValue("cover_url")); u != "" {
		data, err := meta.FetchCover(r.Context(), u)
		if err != nil {
			return nil, err
		}
		return img.ToJPEG(bytes.NewReader(data))
	}
	return nil, nil
}

func metaFromForm(r *http.Request) epub.Metadata {
	m := epub.Metadata{
		Title:       strings.TrimSpace(r.FormValue("title")),
		Series:      strings.TrimSpace(r.FormValue("series")),
		Publisher:   strings.TrimSpace(r.FormValue("publisher")),
		PubDate:     strings.TrimSpace(r.FormValue("pubdate")),
		Language:    epub.NormLang(r.FormValue("language")),
		ISBN:        epub.CleanISBN(r.FormValue("isbn")),
		Description: strings.TrimSpace(r.FormValue("description")),
		Identifiers: map[string]string{},
	}
	for _, a := range strings.Split(r.FormValue("authors"), "\n") {
		if a = strings.TrimSpace(a); a != "" {
			m.Authors = append(m.Authors, a)
		}
	}
	if si := strings.TrimSpace(r.FormValue("series_index")); si != "" {
		if f, err := strconv.ParseFloat(strings.ReplaceAll(si, ",", "."), 64); err == nil {
			m.SeriesIndex = &f
		}
	}
	if ids := r.FormValue("identifiers"); ids != "" {
		_ = json.Unmarshal([]byte(ids), &m.Identifiers)
	}
	return m
}

// ---- upload and review ---------------------------------------------------------

func (s *Server) uploadForm(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "upload.html", nil)
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	// Stream the multipart body: the EPUB goes to disk as it arrives.
	mr, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "multipart form expected", http.StatusBadRequest)
		return
	}
	var (
		filename string
		staged   *store.Staging
		coverBuf *bytes.Buffer
		epubPath string
	)
	tmp, err := os.CreateTemp(s.Library.StagingDir(), "upload-*")
	if err != nil {
		s.fail(w, err)
		return
	}
	epubPath = tmp.Name()
	defer os.Remove(epubPath)
	gotFile, csrfOK := false, false
	se := r.Context().Value(keySession).(*store.Session)
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			tmp.Close()
			s.fail(w, err)
			return
		}
		switch part.FormName() {
		case "csrf":
			v, _ := io.ReadAll(io.LimitReader(part, 1024))
			csrfOK = string(v) == se.CSRF
		case "epub":
			filename = part.FileName()
			if _, err := io.Copy(tmp, part); err != nil {
				tmp.Close()
				s.fail(w, err)
				return
			}
			gotFile = true
		case "cover":
			coverBuf = &bytes.Buffer{}
			io.Copy(coverBuf, io.LimitReader(part, 20<<20))
			if coverBuf.Len() == 0 {
				coverBuf = nil
			}
		}
		part.Close()
	}
	tmp.Close()
	if !csrfOK {
		http.Error(w, "bad csrf token", http.StatusForbidden)
		return
	}
	if !gotFile {
		flash(w, "Choose an EPUB")
		http.Redirect(w, r, "/upload", http.StatusSeeOther)
		return
	}
	f, err := os.Open(epubPath)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer f.Close()
	var cover io.Reader
	if coverBuf != nil {
		cover = coverBuf
	}
	staged, err = s.Library.Stage(r.Context(), user(r).ID, strings.TrimSuffix(filename, ".epub"), f, cover, s.Lookup)
	var dup *library.DuplicateError
	if errors.As(err, &dup) {
		flash(w, "That file is already in the library")
		http.Redirect(w, r, fmt.Sprintf("/books/%d", dup.BookID), http.StatusSeeOther)
		return
	}
	if err != nil {
		flash(w, "Upload failed: "+err.Error())
		http.Redirect(w, r, "/upload", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/upload/"+staged.ID, http.StatusSeeOther)
}

type reviewData struct {
	Staging    *store.Staging
	Current    epub.Metadata
	Form       epub.Metadata
	Candidates []meta.Candidate
	Errors     map[string]string
	CoverURL   string
}

func (s *Server) stagingFromPath(w http.ResponseWriter, r *http.Request) (*store.Staging, bool) {
	st, err := s.Store.Staging(r.Context(), r.PathValue("sid"))
	if errors.Is(err, store.ErrNotFound) || (err == nil && st.UserID != user(r).ID) {
		http.NotFound(w, r)
		return nil, false
	}
	if err != nil {
		s.fail(w, err)
		return nil, false
	}
	return st, true
}

func (s *Server) review(w http.ResponseWriter, r *http.Request) {
	st, ok := s.stagingFromPath(w, r)
	if !ok {
		return
	}
	d := reviewData{Staging: st}
	_ = json.Unmarshal([]byte(st.Metadata), &d.Current)
	_ = json.Unmarshal([]byte(st.Candidates), &d.Candidates)
	_ = json.Unmarshal([]byte(st.Errors), &d.Errors)
	// Prefill: the file's own metadata, with gaps filled from the best
	// candidate (ADR 0005).
	form := toCandidate(d.Current)
	if len(d.Candidates) > 0 {
		form = meta.Merge(form, d.Candidates[0])
	}
	d.Form = fromCandidate(form, d.Current.Identifiers)
	if !st.HasCover {
		d.CoverURL = form.CoverURL
	}
	s.render(w, r, "review.html", d)
}

func toCandidate(m epub.Metadata) meta.Candidate {
	return meta.Candidate{Title: m.Title, Authors: m.Authors, Series: m.Series, SeriesIndex: m.SeriesIndex, Publisher: m.Publisher, PubDate: m.PubDate, Language: m.Language, ISBN: m.ISBN, Description: m.Description}
}

func fromCandidate(c meta.Candidate, idents map[string]string) epub.Metadata {
	return epub.Metadata{Title: c.Title, Authors: c.Authors, Series: c.Series, SeriesIndex: c.SeriesIndex, Publisher: c.Publisher, PubDate: c.PubDate, Language: c.Language, ISBN: c.ISBN, Description: c.Description, Identifiers: idents}
}

func (s *Server) commit(w http.ResponseWriter, r *http.Request) {
	st, ok := s.stagingFromPath(w, r)
	if !ok {
		return
	}
	m := metaFromForm(r)
	var current epub.Metadata
	_ = json.Unmarshal([]byte(st.Metadata), &current)
	m.Identifiers = current.Identifiers
	if m.Title == "" {
		flash(w, "A title is required")
		http.Redirect(w, r, "/upload/"+st.ID, http.StatusSeeOther)
		return
	}
	id, err := s.Library.Commit(r.Context(), st, m, strings.TrimSpace(r.FormValue("cover_url")))
	var dup *library.DuplicateError
	if errors.As(err, &dup) {
		s.Library.Discard(r.Context(), st.ID)
		flash(w, "That file is already in the library")
		http.Redirect(w, r, fmt.Sprintf("/books/%d", dup.BookID), http.StatusSeeOther)
		return
	}
	if err != nil {
		flash(w, "Import failed: "+err.Error())
		http.Redirect(w, r, "/upload/"+st.ID, http.StatusSeeOther)
		return
	}
	flash(w, "Added "+m.Title)
	http.Redirect(w, r, fmt.Sprintf("/books/%d", id), http.StatusSeeOther)
}

func (s *Server) discard(w http.ResponseWriter, r *http.Request) {
	st, ok := s.stagingFromPath(w, r)
	if !ok {
		return
	}
	s.Library.Discard(r.Context(), st.ID)
	http.Redirect(w, r, "/upload", http.StatusSeeOther)
}

// StagingCover serves the staged cover for the review page.
func (s *Server) stagingCover(w http.ResponseWriter, r *http.Request) {
	st, ok := s.stagingFromPath(w, r)
	if !ok {
		return
	}
	http.ServeFile(w, r, s.Library.StagingCover(st.ID))
}

// ---- devices ----------------------------------------------------------------

type devicesData struct {
	Devices     []store.Device
	NewPassword string
	NewLabel    string
	Unmatched   []store.Unmatched
	BaseURL     string
}

func (s *Server) devices(w http.ResponseWriter, r *http.Request) {
	u := user(r)
	ds, err := s.Store.Devices(r.Context(), u.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	um, _ := s.Store.UnmatchedProgress(r.Context(), u.ID)
	d := devicesData{Devices: ds, Unmatched: um, BaseURL: baseURL(r)}
	if c, err := r.Cookie("new_device"); err == nil && c.Value != "" {
		if i := strings.IndexByte(c.Value, '|'); i > 0 {
			d.NewLabel, d.NewPassword = c.Value[:i], c.Value[i+1:]
		}
		http.SetCookie(w, &http.Cookie{Name: "new_device", Path: "/devices", MaxAge: -1})
	}
	s.render(w, r, "devices.html", d)
}

func (s *Server) addDevice(w http.ResponseWriter, r *http.Request) {
	label := strings.TrimSpace(r.FormValue("label"))
	if label == "" {
		label = "reader"
	}
	if len(label) > 64 {
		label = label[:64]
	}
	pw := auth.NewDevicePassword()
	pd, md := auth.Digests(pw)
	if _, err := s.Store.AddDevice(r.Context(), user(r).ID, label, pd, md); err != nil {
		s.fail(w, err)
		return
	}
	// Shown once, on the next page load, then gone (ADR 0010).
	http.SetCookie(w, &http.Cookie{Name: "new_device", Value: strings.ReplaceAll(label, "|", "") + "|" + pw, Path: "/devices", MaxAge: 60, HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/devices", http.StatusSeeOther)
}

func (s *Server) revokeDevice(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.Store.DeleteDevice(r.Context(), user(r).ID, id); err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, "/devices", http.StatusSeeOther)
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	log.Printf("web: %v", err)
	http.Error(w, "internal error: "+err.Error(), http.StatusInternalServerError)
}

// Package library owns the files under STATE_DIR (ADR 0003) and the import
// of a staged upload into the library (ADR 0004).
package library

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"

	"code.abwesend.com/homelab/book-sync/internal/epub"
	"code.abwesend.com/homelab/book-sync/internal/img"
	"code.abwesend.com/homelab/book-sync/internal/meta"
	"code.abwesend.com/homelab/book-sync/internal/store"
)

type Library struct {
	Root  string // STATE_DIR
	Store *store.Store
}

func New(root string, st *store.Store) (*Library, error) {
	l := &Library{Root: root, Store: st}
	for _, d := range []string{l.BooksDir(), l.CoversDir(), l.ThumbsDir(), l.StagingDir()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	return l, nil
}

func (l *Library) BooksDir() string   { return filepath.Join(l.Root, "library", "books") }
func (l *Library) CoversDir() string  { return filepath.Join(l.Root, "library", "covers") }
func (l *Library) ThumbsDir() string  { return filepath.Join(l.Root, "library", "thumbs") }
func (l *Library) StagingDir() string { return filepath.Join(l.Root, "staging") }

func (l *Library) BookPath(id int64) string {
	return filepath.Join(l.BooksDir(), fmt.Sprintf("%d.epub", id))
}
func (l *Library) CoverPath(id int64) string {
	return filepath.Join(l.CoversDir(), fmt.Sprintf("%d.jpg", id))
}
func (l *Library) ThumbPath(id int64) string {
	return filepath.Join(l.ThumbsDir(), fmt.Sprintf("%d.jpg", id))
}

func (l *Library) StagingEpub(id string) string  { return filepath.Join(l.StagingDir(), id+".epub") }
func (l *Library) StagingCover(id string) string { return filepath.Join(l.StagingDir(), id+".cover") }

// Stage stores an upload and its optional cover, reads the EPUB and runs the
// lookup. It returns the staging record already saved.
func (l *Library) Stage(ctx context.Context, userID int64, filename string, file io.Reader, cover io.Reader, lookup meta.Lookup) (*store.Staging, error) {
	l.Sweep(ctx) // ADR 0004: stale uploads go at start and on each upload
	id := fmt.Sprintf("%d-%s", time.Now().UnixNano(), randomSuffix())
	path := l.StagingEpub(id)
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(f, file); err != nil {
		f.Close()
		os.Remove(path)
		return nil, err
	}
	f.Close()
	cleanup := func() { os.Remove(path); os.Remove(l.StagingCover(id)) }

	info, err := epub.Read(path)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("not a usable EPUB: %w", err)
	}
	hash, err := epub.PartialMD5(path)
	if err != nil {
		cleanup()
		return nil, err
	}
	if bookID, err := l.Store.BookByHash(ctx, hash); err == nil {
		cleanup()
		return nil, &DuplicateError{BookID: bookID}
	}

	hasCover := false
	if cover != nil {
		data, err := io.ReadAll(io.LimitReader(cover, 20<<20))
		if err == nil && len(data) > 0 {
			if jpg, err := img.ToJPEG(bytes.NewReader(data)); err == nil {
				hasCover = os.WriteFile(l.StagingCover(id), jpg, 0o600) == nil
			}
		}
	}
	if !hasCover && info.CoverPath != "" {
		if data, err := epub.ReadEntry(path, info.CoverPath); err == nil {
			if jpg, err := img.ToJPEG(bytes.NewReader(data)); err == nil {
				hasCover = os.WriteFile(l.StagingCover(id), jpg, 0o600) == nil
			}
		}
	}

	m := info.Metadata
	if m.Title == "" {
		m.Title = filename
	}
	q := meta.Query{ISBN: m.ISBN, Title: m.Title, Language: m.Language}
	if len(m.Authors) > 0 {
		q.Author = m.Authors[0]
	}
	res := lookup.Run(ctx, q)

	mj, _ := json.Marshal(m)
	cj, _ := json.Marshal(res.Candidates)
	ej, _ := json.Marshal(res.Errors)
	st := store.Staging{ID: id, UserID: userID, Filename: filename, FileHash: hash, Metadata: string(mj), Candidates: string(cj), Errors: string(ej), HasCover: hasCover}
	if err := l.Store.PutStaging(ctx, st); err != nil {
		cleanup()
		return nil, err
	}
	return &st, nil
}

type DuplicateError struct{ BookID int64 }

func (e *DuplicateError) Error() string {
	return fmt.Sprintf("already in the library as book %d", e.BookID)
}

// Commit writes the chosen metadata into the staged EPUB, moves it into the
// library and inserts the row (ADR 0004). coverURL, when set, is downloaded
// and replaces the staged cover.
func (l *Library) Commit(ctx context.Context, st *store.Staging, m epub.Metadata, coverURL string) (int64, error) {
	src := l.StagingEpub(st.ID)
	var cover []byte
	if coverURL != "" {
		data, err := meta.FetchCover(ctx, coverURL)
		if err != nil {
			return 0, fmt.Errorf("cover download: %w", err)
		}
		jpg, err := img.ToJPEG(bytes.NewReader(data))
		if err != nil {
			return 0, fmt.Errorf("cover download: not an image: %w", err)
		}
		cover = jpg
	} else if st.HasCover {
		cover, _ = os.ReadFile(l.StagingCover(st.ID))
	}

	tmp := src + ".rewritten"
	if err := epub.Rewrite(src, tmp, m, cover); err != nil {
		os.Remove(tmp)
		return 0, fmt.Errorf("rewrite: %w", err)
	}
	hash, err := epub.PartialMD5(tmp)
	if err != nil {
		os.Remove(tmp)
		return 0, err
	}
	if bookID, err := l.Store.BookByHash(ctx, hash); err == nil {
		os.Remove(tmp)
		return 0, &DuplicateError{BookID: bookID}
	}
	fi, err := os.Stat(tmp)
	if err != nil {
		os.Remove(tmp)
		return 0, err
	}
	b := &store.Book{
		Title: m.Title, Authors: m.Authors, Series: m.Series, SeriesIndex: m.SeriesIndex,
		Publisher: m.Publisher, PubDate: m.PubDate, Language: m.Language, ISBN: m.ISBN,
		Description: m.Description, Identifiers: m.Identifiers,
		FileSize: fi.Size(), FileHash: hash, HasCover: cover != nil,
	}
	id, err := l.Store.InsertBook(ctx, b)
	if err != nil {
		os.Remove(tmp)
		return 0, err
	}
	if err := os.Rename(tmp, l.BookPath(id)); err != nil {
		_ = l.Store.DeleteBook(ctx, id)
		os.Remove(tmp)
		return 0, err
	}
	if cover != nil {
		if err := l.SetCover(ctx, id, cover); err != nil {
			log.Printf("library: cover for %d: %v", id, err)
		}
	}
	l.Discard(ctx, st.ID)
	return id, nil
}

// SetCover stores a cover and its thumbnail and updates the flags. The
// image must decode (JPEG or PNG); it is stored as given, so callers that
// want a JPEG on disk convert first.
func (l *Library) SetCover(ctx context.Context, id int64, data []byte) error {
	th, err := img.Thumbnail(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("cover: %w", err)
	}
	if err := os.WriteFile(l.CoverPath(id), data, 0o600); err != nil {
		return err
	}
	hasThumb := os.WriteFile(l.ThumbPath(id), th, 0o600) == nil
	return l.Store.SetCoverFlags(ctx, id, true, hasThumb)
}

// Discard removes a staged upload and its record.
func (l *Library) Discard(ctx context.Context, id string) {
	os.Remove(l.StagingEpub(id))
	os.Remove(l.StagingCover(id))
	_ = l.Store.DeleteStaging(ctx, id)
}

// Delete removes a book's files and row.
func (l *Library) Delete(ctx context.Context, id int64) error {
	if err := l.Store.DeleteBook(ctx, id); err != nil {
		return err
	}
	os.Remove(l.BookPath(id))
	os.Remove(l.CoverPath(id))
	os.Remove(l.ThumbPath(id))
	return nil
}

// Sweep removes staged uploads older than 24 hours (ADR 0004).
func (l *Library) Sweep(ctx context.Context) {
	ids, err := l.Store.StaleStaging(ctx, 24*time.Hour)
	if err != nil {
		log.Printf("library: sweep: %v", err)
		return
	}
	for _, id := range ids {
		l.Discard(ctx, id)
	}
	// Files without a record, from a crash between write and insert.
	entries, _ := os.ReadDir(l.StagingDir())
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > 24*time.Hour {
			os.Remove(filepath.Join(l.StagingDir(), e.Name()))
		}
	}
}

func randomSuffix() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return fmt.Sprintf("%x", b)
}

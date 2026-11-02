package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestProgressAliasesAndStatus(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	u, _ := s.EnsureUser(ctx, "ben")
	other, _ := s.EnsureUser(ctx, "krissi")
	id, err := s.InsertBook(ctx, &Book{Title: "The Book", Authors: []string{"A"}, FileHash: "h-current", FileSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddAlias(ctx, "h-old", id); err != nil {
		t.Fatal(err)
	}

	// Unknown document: stored, no status.
	if _, err := s.PutProgress(ctx, u.ID, Progress{Document: "unknown", Progress: "x", Percentage: 0.5}); err != nil {
		t.Fatal(err)
	}
	um, _ := s.UnmatchedProgress(ctx, u.ID)
	if len(um) != 1 || um[0].Document != "unknown" {
		t.Fatalf("unmatched %v", um)
	}

	// Write under the old hash, read under the current: same book.
	if _, err := s.PutProgress(ctx, u.ID, Progress{Document: "h-old", Progress: "p1", Percentage: 0.3, Timestamp: 100}); err != nil {
		t.Fatal(err)
	}
	p, err := s.GetProgress(ctx, u.ID, "h-current")
	if err != nil || p.Progress != "p1" || p.Document != "h-current" {
		t.Fatalf("got %+v %v", p, err)
	}
	b, _ := s.BookForUser(ctx, id, u.ID)
	if b.Status != StatusReading || b.Progress != 0.3 {
		t.Fatalf("status %q progress %v", b.Status, b.Progress)
	}
	// The other user sees nothing.
	if _, err := s.GetProgress(ctx, other.ID, "h-current"); err != ErrNotFound {
		t.Fatalf("other user: %v", err)
	}
	ob, _ := s.BookForUser(ctx, id, other.ID)
	if ob.Status != StatusUnread {
		t.Fatalf("other user status %q", ob.Status)
	}

	// Newest wins across aliases.
	s.PutProgress(ctx, u.ID, Progress{Document: "h-current", Progress: "p2", Percentage: 0.6, Timestamp: 200})
	s.PutProgress(ctx, u.ID, Progress{Document: "h-old", Progress: "p-older", Percentage: 0.4, Timestamp: 150})
	p, _ = s.GetProgress(ctx, u.ID, "h-old")
	if p.Progress != "p2" {
		t.Fatalf("newest should win, got %q", p.Progress)
	}

	// 98 percent finishes; a later lower write does not unfinish.
	s.PutProgress(ctx, u.ID, Progress{Document: "h-current", Progress: "end", Percentage: 0.99, Timestamp: 300})
	b, _ = s.BookForUser(ctx, id, u.ID)
	if b.Status != StatusFinished {
		t.Fatalf("status %q", b.Status)
	}
	s.PutProgress(ctx, u.ID, Progress{Document: "h-current", Progress: "again", Percentage: 0.1, Timestamp: 400})
	b, _ = s.BookForUser(ctx, id, u.ID)
	if b.Status != StatusFinished {
		t.Fatalf("re-read must stay finished, got %q", b.Status)
	}
	// Manual unread, then the next write makes it reading again.
	s.SetStatus(ctx, u.ID, id, StatusUnread)
	s.PutProgress(ctx, u.ID, Progress{Document: "h-current", Progress: "x", Percentage: 0.2, Timestamp: 500})
	b, _ = s.BookForUser(ctx, id, u.ID)
	if b.Status != StatusReading {
		t.Fatalf("after manual unread + write: %q", b.Status)
	}
}

func TestListBooksFilters(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	u, _ := s.EnsureUser(ctx, "ben")
	a, _ := s.InsertBook(ctx, &Book{Title: "The Alpha", Authors: []string{"Zoë Quinn"}, FileHash: "a", FileSize: 1})
	bID, _ := s.InsertBook(ctx, &Book{Title: "Beta", Authors: []string{"Other"}, Series: "Reihe", FileHash: "b", FileSize: 1})
	s.SetShelf(ctx, u.ID, a, true)
	s.SetStatus(ctx, u.ID, bID, StatusFinished)

	books, total, _ := s.ListBooks(ctx, ListQuery{UserID: u.ID, Search: "quinn"})
	if total != 1 || books[0].ID != a || !books[0].OnShelf {
		t.Fatalf("search by author: %d %+v", total, books)
	}
	_, total, _ = s.ListBooks(ctx, ListQuery{UserID: u.ID, Search: "reihe"})
	if total != 1 {
		t.Fatalf("search by series: %d", total)
	}
	_, total, _ = s.ListBooks(ctx, ListQuery{UserID: u.ID, Shelf: true})
	if total != 1 {
		t.Fatalf("shelf: %d", total)
	}
	books, total, _ = s.ListBooks(ctx, ListQuery{UserID: u.ID, Status: StatusUnread})
	if total != 1 || books[0].ID != a {
		t.Fatalf("unread: %d", total)
	}
	// Activity order: the book synced last comes first, unsynced books after
	// it, newest added first.
	books, _, _ = s.ListBooks(ctx, ListQuery{UserID: u.ID, OrderBy: "activity"})
	if len(books) != 2 || books[0].ID != bID || books[1].ID != a {
		t.Fatalf("activity without progress: %+v", books)
	}
	s.AddAlias(ctx, "old-a", a)
	s.PutProgress(ctx, u.ID, Progress{Document: "old-a", Progress: "1", Percentage: 0.1, Timestamp: 1000})
	s.PutProgress(ctx, u.ID, Progress{Document: "b", Progress: "1", Percentage: 0.1, Timestamp: 500})
	books, _, _ = s.ListBooks(ctx, ListQuery{UserID: u.ID, OrderBy: "activity"})
	if len(books) != 2 || books[0].ID != a || books[1].ID != bID {
		t.Fatalf("activity with progress: %+v", books)
	}
	other, _ := s.EnsureUser(ctx, "krissi")
	books, _, _ = s.ListBooks(ctx, ListQuery{UserID: other.ID, OrderBy: "activity"})
	if books[0].ID != bID {
		t.Fatalf("activity is per user: %+v", books)
	}

	books, _, _ = s.ListBooks(ctx, ListQuery{UserID: u.ID, Status: StatusFinished})
	if len(books) != 1 || books[0].ID != bID || books[0].Status != StatusFinished {
		t.Fatalf("finished: %+v", books)
	}
	books, _, _ = s.ListBooks(ctx, ListQuery{UserID: u.ID, OrderBy: "title"})
	if books[0].Title != "The Alpha" { // sorted as "Alpha, The"
		t.Fatalf("title order: %q first", books[0].Title)
	}
	books, _, _ = s.ListBooks(ctx, ListQuery{UserID: u.ID, Limit: 1, Offset: 1, OrderBy: "title"})
	if len(books) != 1 || books[0].Title != "Beta" {
		t.Fatalf("paging: %+v", books)
	}
	authors, _ := s.Authors(ctx)
	if len(authors) != 2 {
		t.Fatalf("authors %v", authors)
	}
	if err := s.DeleteBook(ctx, a); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BookByHash(ctx, "a"); err != ErrNotFound {
		t.Fatal("alias must cascade")
	}
}

func TestSortTitle(t *testing.T) {
	for in, want := range map[string]string{"The Hobbit": "Hobbit, The", "Der Schwarm": "Schwarm, Der", "Dune": "Dune", "A": "A"} {
		if got := SortTitle(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestDevicesAndSessions(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	u, _ := s.EnsureUser(ctx, "ben")
	id, err := s.AddDevice(ctx, u.ID, "kobo", "pw", "md5")
	if err != nil {
		t.Fatal(err)
	}
	d, _ := s.DeviceDigests(ctx, u.ID)
	if len(d) != 1 || d[0].PwDigest != "pw" {
		t.Fatalf("%+v", d)
	}
	s.DeleteDevice(ctx, u.ID, id)
	d, _ = s.DeviceDigests(ctx, u.ID)
	if len(d) != 0 {
		t.Fatal("device not deleted")
	}
	if err := s.CreateSession(ctx, "sid", u.ID, "csrf", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Session(ctx, "sid"); err != ErrNotFound {
		t.Fatal("zero ttl session must be expired")
	}
}

// A database from before the first migration keeps its rows and gains the
// column, and opening it twice changes nothing.
func TestMigrateExistingDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "t.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := s.EnsureUser(ctx, "ben")
	s.Close()

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`ALTER TABLE progress DROP COLUMN position`,
		`PRAGMA user_version = 0`,
		`INSERT INTO progress(user_id, document, progress, percentage, device, device_id, timestamp) VALUES (1, 'old', '/x', 0.4, 'd', 'D', 100)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	for range 2 {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		p, err := s.GetProgress(ctx, u.ID, "old")
		if err != nil || p.Progress != "/x" || p.Position != nil {
			t.Fatalf("%v %+v", err, p)
		}
		s.Close()
	}
}

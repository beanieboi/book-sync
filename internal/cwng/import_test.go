package cwng

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"code.abwesend.com/homelab/book-sync/internal/epub"
	"code.abwesend.com/homelab/book-sync/internal/store"
)

// fixture builds a tiny CWNG export: two live books, one deleted book whose
// hash a live book shares, progress by book ID and by hash, 0-100
// percentages, one shelf.
func fixture(t *testing.T) (config, library string) {
	t.Helper()
	root := t.TempDir()
	config, library = filepath.Join(root, "config"), filepath.Join(root, "library")
	os.MkdirAll(config, 0o700)
	os.MkdirAll(library, 0o700)

	writeBook := func(dir, title string) string {
		os.MkdirAll(filepath.Join(library, dir), 0o700)
		path := filepath.Join(library, dir, "book.epub")
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, _ := zw.CreateHeader(&zip.FileHeader{Name: "mimetype", Method: zip.Store})
		w.Write([]byte("application/epub+zip"))
		w, _ = zw.Create("META-INF/container.xml")
		w.Write([]byte(`<container><rootfiles><rootfile full-path="c.opf"/></rootfiles></container>`))
		w, _ = zw.Create("c.opf")
		w.Write([]byte(`<package><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>` + title + `</dc:title></metadata><manifest/></package>`))
		w, _ = zw.Create("x.xhtml")
		w.Write([]byte(strings.Repeat(title, 500)))
		zw.Close()
		os.WriteFile(path, buf.Bytes(), 0o600)
		os.WriteFile(filepath.Join(library, dir, "cover.jpg"), []byte("not a jpeg"), 0o600)
		return path
	}
	p1 := writeBook("A/One (1)", "One")
	writeBook("B/Two (2)", "Two")
	h1, _ := epub.PartialMD5(p1)

	m, err := sql.Open("sqlite", filepath.Join(library, "metadata.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, q := range []string{
		`CREATE TABLE books(id INTEGER PRIMARY KEY, title TEXT, sort TEXT, timestamp TEXT, pubdate TEXT, series_index REAL, author_sort TEXT, path TEXT, uuid TEXT, has_cover INT, last_modified TEXT)`,
		`CREATE TABLE data(id INTEGER PRIMARY KEY, book INT, format TEXT, uncompressed_size INT, name TEXT)`,
		`CREATE TABLE authors(id INTEGER PRIMARY KEY, name TEXT, sort TEXT, link TEXT)`,
		`CREATE TABLE books_authors_link(id INTEGER PRIMARY KEY, book INT, author INT)`,
		`CREATE TABLE series(id INTEGER PRIMARY KEY, name TEXT, sort TEXT, link TEXT)`,
		`CREATE TABLE books_series_link(id INTEGER PRIMARY KEY, book INT, series INT)`,
		`CREATE TABLE publishers(id INTEGER PRIMARY KEY, name TEXT, sort TEXT, link TEXT)`,
		`CREATE TABLE books_publishers_link(id INTEGER PRIMARY KEY, book INT, publisher INT)`,
		`CREATE TABLE languages(id INTEGER PRIMARY KEY, lang_code TEXT, link TEXT)`,
		`CREATE TABLE books_languages_link(id INTEGER PRIMARY KEY, book INT, lang_code INT, item_order INT)`,
		`CREATE TABLE comments(id INTEGER PRIMARY KEY, book INT, text TEXT)`,
		`CREATE TABLE identifiers(id INTEGER PRIMARY KEY, book INT, type TEXT, val TEXT)`,
		`CREATE TABLE book_format_checksums(id INTEGER PRIMARY KEY, book INT, format TEXT, checksum TEXT, version TEXT, created TEXT)`,
		`INSERT INTO books VALUES (1,'One','One','2026-07-08 07:08:56+00:00','2009-04-11 07:00:00+00:00',1,'A','A/One (1)','u1',1,''), (2,'Two','Two','2026-07-09 07:08:56+00:00','0101-01-01 00:00:00+00:00',3,'B','B/Two (2)','u2',1,'')`,
		`INSERT INTO data VALUES (1,1,'EPUB',1,'book'), (2,2,'EPUB',1,'book'), (3,2,'PDF',1,'book')`,
		`INSERT INTO authors VALUES (1,'Ann Author','Author, Ann',''), (2,'Bob Writer','Writer, Bob','')`,
		`INSERT INTO books_authors_link VALUES (1,1,1), (2,2,2), (3,2,1)`,
		`INSERT INTO series VALUES (1,'Saga','Saga','')`, `INSERT INTO books_series_link VALUES (1,2,1)`,
		`INSERT INTO publishers VALUES (1,'Pub','Pub','')`, `INSERT INTO books_publishers_link VALUES (1,1,1)`,
		`INSERT INTO languages VALUES (1,'deu','')`, `INSERT INTO books_languages_link VALUES (1,1,1,0)`,
		`INSERT INTO comments VALUES (1,1,'<p>Hello &amp; <b>bye</b></p>')`,
		`INSERT INTO identifiers VALUES (1,1,'isbn','978-3-16-148410-0'), (2,1,'hardcover-id','42')`,
		// Book 1's current hash, an older hash of book 1, the same old hash
		// under deleted book 7, and a hash only a deleted book had.
		`INSERT INTO book_format_checksums VALUES (1,1,'EPUB','` + h1 + `','koreader','2026-07-23'), (2,1,'EPUB','11111111111111111111111111111111','koreader','2026-07-10'), (3,7,'EPUB','11111111111111111111111111111111','koreader','2026-07-01'), (4,9,'EPUB','99999999999999999999999999999999','koreader','2026-07-01')`,
	} {
		if _, err := m.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	a, err := sql.Open("sqlite", filepath.Join(config, "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	for _, q := range []string{
		`CREATE TABLE user(id INTEGER PRIMARY KEY, name TEXT, email TEXT, role INT)`,
		`CREATE TABLE kosync_progress(id INTEGER PRIMARY KEY, user_id INT, document TEXT, progress TEXT, percentage REAL, device TEXT, device_id TEXT, timestamp TEXT)`,
		`CREATE TABLE book_read_link(id INTEGER PRIMARY KEY, book_id INT, user_id INT, read_status INT, last_modified TEXT, last_time_started_reading TEXT, times_started_reading INT)`,
		`CREATE TABLE shelf(id INTEGER PRIMARY KEY, uuid TEXT, name TEXT, is_public INT, user_id INT, kobo_sync INT, created TEXT, last_modified TEXT)`,
		`CREATE TABLE book_shelf_link(id INTEGER PRIMARY KEY, book_id INT, "order" INT, shelf INT, date_added TEXT)`,
		`INSERT INTO user VALUES (1,'ben','',479), (2,'Guest','',32), (3,'kris','',479)`,
		// ben: book 1 by ID (older), then deleted book 7 which resolves to
		// book 1 through the shared hash (newer, wins); book 2 by ID.
		// kris: book 1 by its hash string; one unresolvable row.
		`INSERT INTO kosync_progress VALUES (1,1,'1','/body/p[1]',43.0,'Kobo','K','2026-07-08 13:22:54.823404'), (2,1,'7','/body/p[9]',62.5,'Kobo','K','2026-07-23 13:22:54.823404'), (3,1,'2','/body/p[2]',99.5,'CrossPoint','cp','2026-08-10 10:00:00.000000'), (4,3,'` + h1 + `','/x',7.42,'Kindle','KP','2026-08-02 20:17:15.870511'), (5,3,'e2ad7321eaec5c8cd2cc26348af1f812','/y',8,'Kindle','KP','2026-08-02 20:17:15.870511')`,
		`INSERT INTO book_read_link VALUES (1,1,1,2,'','',0), (2,2,1,1,'','',0), (3,1,3,3,'','',0), (4,7,1,1,'','',0)`,
		`INSERT INTO shelf VALUES (1,'s1','Reading list',0,3,0,'',''), (2,'s2','Other',0,1,0,'','')`,
		`INSERT INTO book_shelf_link VALUES (1,1,1,1,''), (2,2,2,1,''), (3,1,1,2,'')`,
	} {
		if _, err := a.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return config, library
}

func TestImport(t *testing.T) {
	config, library := fixture(t)
	out := filepath.Join(t.TempDir(), "state")
	var report bytes.Buffer
	err := Import(context.Background(), Options{
		Config: config, Library: library, Out: out,
		Users: map[string]string{"ben": "ben", "kris": "krissi"}, Shelves: map[string]string{"kris": "Reading list"},
		Report: &report,
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, report.String())
	}
	rep := report.String()
	for _, want := range []string{
		"format PDF skipped", "books: 2 of 2 imported", "2 aliases added, 1 belonged only to deleted books",
		`document "e2ad7321eaec5c8cd2cc26348af1f812" matches no book`, "progress: 3 rows written, 1 unresolved",
		`shelf "Reading list" for "kris": 2 books`, `shelf "Other" of "ben": not carried over`, `user skipped: "Guest"`,
	} {
		if !strings.Contains(rep, want) {
			t.Errorf("report lacks %q:\n%s", want, rep)
		}
	}

	ctx := context.Background()
	st, err := store.Open(filepath.Join(out, "book-sync.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ben, _ := st.UserByName(ctx, "ben")
	krissi, _ := st.UserByName(ctx, "krissi")
	if _, err := st.UserByName(ctx, "Guest"); err == nil {
		t.Error("Guest imported")
	}

	b1, err := st.Book(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if b1.Title != "One" || b1.Authors[0] != "Ann Author" || b1.Publisher != "Pub" || b1.Language != "de" || b1.PubDate != "2009-04-11" {
		t.Errorf("book 1: %+v", b1)
	}
	if b1.ISBN != "9783161484100" || b1.Identifiers["hardcover-id"] != "42" || b1.Description != "Hello & bye" {
		t.Errorf("book 1 isbn %q idents %v desc %q", b1.ISBN, b1.Identifiers, b1.Description)
	}
	if b1.Created.Year() != 2026 || b1.Created.Month() != 7 {
		t.Errorf("created %v", b1.Created)
	}
	if b1.HasCover || b1.HasThumb {
		t.Error("a broken cover.jpg must not set the flags")
	}
	b2, _ := st.Book(ctx, 2)
	if b2.Series != "Saga" || b2.SeriesIndex == nil || *b2.SeriesIndex != 3 || b2.PubDate != "" || len(b2.Authors) != 2 {
		t.Errorf("book 2: %+v", b2)
	}
	if _, err := os.Stat(filepath.Join(out, "library", "books", "1.epub")); err != nil {
		t.Error("book file not copied")
	}

	// Old hash and deleted book 7's hash point at book 1.
	if id, err := st.BookByHash(ctx, "11111111111111111111111111111111"); err != nil || id != 1 {
		t.Errorf("old hash alias: %d %v", id, err)
	}
	if _, err := st.BookByHash(ctx, "99999999999999999999999999999999"); err == nil {
		t.Error("hash of a deleted-only book must be dropped")
	}

	// ben on book 1: the newer row (deleted book 7, 62.5 %) wins, percentage scaled.
	p, err := st.GetProgress(ctx, ben.ID, b1.FileHash)
	if err != nil || p.Progress != "/body/p[9]" || p.Percentage != 0.625 || p.Device != "Kobo" {
		t.Errorf("ben book 1: %+v %v", p, err)
	}
	p, _ = st.GetProgress(ctx, ben.ID, b2.FileHash)
	if p == nil || p.Percentage != 0.995 {
		t.Errorf("ben book 2: %+v", p)
	}
	p, _ = st.GetProgress(ctx, krissi.ID, b1.FileHash)
	if p == nil || p.Percentage != 0.0742 {
		t.Errorf("krissi book 1: %+v", p)
	}

	// Status: ben book 1 "in progress" -> reading even though a deleted
	// row said finished? The explicit rows are applied in table order; the
	// last one for (ben, book 1) is book 7 = finished.
	v1, _ := st.BookForUser(ctx, 1, ben.ID)
	v2, _ := st.BookForUser(ctx, 2, ben.ID)
	k1, _ := st.BookForUser(ctx, 1, krissi.ID)
	if v2.Status != store.StatusFinished || k1.Status != store.StatusReading {
		t.Errorf("status ben/2 %q krissi/1 %q", v2.Status, k1.Status)
	}
	if v1.Status != store.StatusFinished {
		t.Errorf("status ben/1 %q", v1.Status)
	}
	if !k1.OnShelf {
		t.Error("krissi's shelf not carried over")
	}
	if v1.OnShelf {
		t.Error("ben's other shelf must not be carried over")
	}

	// A second run into the same directory is refused.
	if err := Import(context.Background(), Options{Config: config, Library: library, Out: out, Users: map[string]string{"ben": "ben"}, Report: &report}); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Errorf("rerun into non-empty dir: %v", err)
	}
}

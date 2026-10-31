// Package cwng builds a fresh book-sync state directory from a Calibre-Web
// NextGen export (ADR 0012). It runs on a workstation against a copy of the
// CWNG /config and /library directories.
package cwng

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"code.abwesend.com/homelab/book-sync/internal/epub"
	"code.abwesend.com/homelab/book-sync/internal/library"
	"code.abwesend.com/homelab/book-sync/internal/store"
)

func Main(args []string) error {
	fs := flag.NewFlagSet("import-cwng", flag.ContinueOnError)
	config := fs.String("config", "", "CWNG /config directory (holds app.db)")
	lib := fs.String("library", "", "Calibre library directory (holds metadata.db and the books)")
	out := fs.String("out", "", "state directory to create; must not exist or be empty")
	users := fs.String("users", "", "user mapping, cwng-name=book-sync-name, comma-separated")
	shelves := fs.String("shelves", "", "shelf to carry over per user, cwng-name=shelf name, comma-separated")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: book-sync import-cwng --config DIR --library DIR --out DIR --users a=b[,c=d] [--shelves a=Name]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *config == "" || *lib == "" || *out == "" || *users == "" {
		fs.Usage()
		return errors.New("--config, --library, --out and --users are required")
	}
	userMap, err := parseMap(*users)
	if err != nil {
		return err
	}
	shelfMap, err := parseMap(*shelves)
	if err != nil {
		return err
	}
	for u := range shelfMap {
		if _, ok := userMap[u]; !ok {
			return fmt.Errorf("--shelves names user %q which is not in --users", u)
		}
	}
	return Import(context.Background(), Options{Config: *config, Library: *lib, Out: *out, Users: userMap, Shelves: shelfMap, Report: os.Stdout})
}

func parseMap(s string) (map[string]string, error) {
	m := map[string]string{}
	if strings.TrimSpace(s) == "" {
		return m, nil
	}
	for _, kv := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("bad mapping %q, want name=value", kv)
		}
		m[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return m, nil
}

type Options struct {
	Config, Library, Out string
	Users                map[string]string // cwng username -> book-sync username
	Shelves              map[string]string // cwng username -> shelf name
	Report               io.Writer
}

type calibreBook struct {
	id          int64
	title       string
	pubdate     string
	seriesIndex float64
	path        string
	timestamp   string
	format      string
	fileName    string
}

// Import does the work. Every decision follows ADR 0012.
func Import(ctx context.Context, o Options) error {
	if err := checkEmpty(o.Out); err != nil {
		return err
	}
	appDB, err := openRO(filepath.Join(o.Config, "app.db"))
	if err != nil {
		return err
	}
	defer appDB.Close()
	metaDB, err := openRO(filepath.Join(o.Library, "metadata.db"))
	if err != nil {
		return err
	}
	defer metaDB.Close()
	if err := requireColumns(appDB, "kosync_progress", "user_id", "document", "progress", "percentage", "device", "device_id", "timestamp"); err != nil {
		return err
	}
	if err := requireColumns(appDB, "book_read_link", "book_id", "user_id", "read_status"); err != nil {
		return err
	}
	if err := requireColumns(appDB, "user", "id", "name"); err != nil {
		return err
	}
	if err := requireColumns(metaDB, "book_format_checksums", "book", "checksum"); err != nil {
		return err
	}
	if err := requireColumns(metaDB, "books", "id", "title", "pubdate", "series_index", "path", "timestamp"); err != nil {
		return err
	}

	rep := func(format string, a ...any) { fmt.Fprintf(o.Report, format+"\n", a...) }
	st, err := store.Open(filepath.Join(o.Out, "book-sync.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	lib, err := library.New(o.Out, st)
	if err != nil {
		return err
	}

	// ---- users ----
	cwUsers := map[int64]string{} // cwng user id -> book-sync username
	bsUsers := map[string]*store.User{}
	rows, err := appDB.QueryContext(ctx, `SELECT id, name FROM user`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return err
		}
		if bs, ok := o.Users[name]; ok {
			cwUsers[id] = bs
			if bsUsers[bs] == nil {
				u, err := st.EnsureUser(ctx, bs)
				if err != nil {
					return err
				}
				bsUsers[bs] = u
			}
		} else {
			rep("user skipped: %q is not in --users", name)
		}
	}
	rows.Close()
	for cw := range o.Users {
		found := false
		for _, v := range cwUsers {
			if v == o.Users[cw] {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("--users names %q, which does not exist in app.db", cw)
		}
	}

	// ---- books ----
	books := map[int64]*calibreBook{}
	rows, err = metaDB.QueryContext(ctx, `SELECT b.id, b.title, COALESCE(b.pubdate, ''), COALESCE(b.series_index, 1), b.path, COALESCE(b.timestamp, ''), d.format, d.name
		FROM books b JOIN data d ON d.book = b.id ORDER BY b.id`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var b calibreBook
		if err := rows.Scan(&b.id, &b.title, &b.pubdate, &b.seriesIndex, &b.path, &b.timestamp, &b.format, &b.fileName); err != nil {
			return err
		}
		if !strings.EqualFold(b.format, "EPUB") {
			rep("book %d %q: format %s skipped", b.id, b.title, b.format)
			continue
		}
		if prev := books[b.id]; prev != nil {
			rep("book %d %q: second EPUB %q skipped", b.id, b.title, b.fileName)
			continue
		}
		bb := b
		books[b.id] = &bb
	}
	rows.Close()
	var allIDs []int64
	rows, _ = metaDB.QueryContext(ctx, `SELECT id, title FROM books ORDER BY id`)
	for rows.Next() {
		var id int64
		var title string
		rows.Scan(&id, &title)
		allIDs = append(allIDs, id)
		if books[id] == nil {
			rep("book %d %q: no EPUB, skipped", id, title)
		}
	}
	rows.Close()

	newID := map[int64]int64{}     // calibre id -> book-sync id
	fileHash := map[int64]string{} // calibre id -> hash of the copied file
	ids := make([]int64, 0, len(books))
	for id := range books {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		b := books[id]
		src := filepath.Join(o.Library, b.path, b.fileName+".epub")
		fi, err := os.Stat(src)
		if err != nil {
			rep("book %d %q: file missing (%s), skipped", id, b.title, src)
			continue
		}
		hash, err := epub.PartialMD5(src)
		if err != nil {
			return err
		}
		if other, err := st.BookByHash(ctx, hash); err == nil {
			rep("book %d %q: identical file to book %d, skipped", id, b.title, other)
			continue
		}
		nb := &store.Book{Title: b.title, FileSize: fi.Size(), FileHash: hash, Identifiers: map[string]string{}}
		if len(b.pubdate) >= 10 && !strings.HasPrefix(b.pubdate, "0101") {
			nb.PubDate = b.pubdate[:10]
		}
		if t, err := time.Parse("2006-01-02 15:04:05", strings.SplitN(b.timestamp, ".", 2)[0]); err == nil {
			nb.Created = t
		} else if t, err := time.Parse("2006-01-02 15:04:05-07:00", b.timestamp); err == nil {
			nb.Created = t
		}
		nb.Authors = queryStrings(ctx, metaDB, `SELECT a.name FROM books_authors_link l JOIN authors a ON a.id = l.author WHERE l.book = ? ORDER BY l.id`, id)
		if s := queryStrings(ctx, metaDB, `SELECT s.name FROM books_series_link l JOIN series s ON s.id = l.series WHERE l.book = ?`, id); len(s) > 0 {
			nb.Series = s[0]
			si := b.seriesIndex
			nb.SeriesIndex = &si
		}
		if p := queryStrings(ctx, metaDB, `SELECT p.name FROM books_publishers_link l JOIN publishers p ON p.id = l.publisher WHERE l.book = ?`, id); len(p) > 0 {
			nb.Publisher = p[0]
		}
		if l := queryStrings(ctx, metaDB, `SELECT g.lang_code FROM books_languages_link l JOIN languages g ON g.id = l.lang_code WHERE l.book = ? ORDER BY l.item_order`, id); len(l) > 0 {
			nb.Language = epub.NormLang(l[0])
		}
		if c := queryStrings(ctx, metaDB, `SELECT text FROM comments WHERE book = ?`, id); len(c) > 0 {
			nb.Description = stripHTML(c[0])
		}
		irows, _ := metaDB.QueryContext(ctx, `SELECT type, val FROM identifiers WHERE book = ?`, id)
		for irows.Next() {
			var typ, val string
			irows.Scan(&typ, &val)
			typ = strings.ToLower(typ)
			switch typ {
			case "isbn", "isbn-13", "isbn-10":
				if nb.ISBN == "" {
					nb.ISBN = epub.CleanISBN(val)
				}
			default:
				nb.Identifiers[typ] = val
			}
		}
		irows.Close()
		bsID, err := st.InsertBook(ctx, nb)
		if err != nil {
			return fmt.Errorf("book %d: %w", id, err)
		}
		if err := copyFile(src, lib.BookPath(bsID)); err != nil {
			return err
		}
		if cover, err := os.ReadFile(filepath.Join(o.Library, b.path, "cover.jpg")); err == nil {
			if err := lib.SetCover(ctx, bsID, cover); err != nil {
				rep("book %d %q: cover not usable: %v", id, b.title, err)
			}
		}
		newID[id] = bsID
		fileHash[id] = hash
	}
	rep("books: %d of %d imported", len(newID), len(allIDs))

	// ---- hashes ----
	// checksum -> calibre book ids that had it, live first.
	byHash := map[string][]int64{}
	rows, err = metaDB.QueryContext(ctx, `SELECT checksum, book FROM book_format_checksums ORDER BY created`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var h string
		var bid int64
		rows.Scan(&h, &bid)
		byHash[h] = append(byHash[h], bid)
	}
	rows.Close()
	// resolveCalibre maps a calibre id (live or deleted) to a book-sync id,
	// following shared hashes to a surviving book.
	resolveCalibre := func(cid int64) (int64, bool) {
		if n, ok := newID[cid]; ok {
			return n, true
		}
		for h, owners := range byHash {
			if !containsID(owners, cid) {
				continue
			}
			for _, other := range owners {
				if n, ok := newID[other]; ok {
					return n, true
				}
			}
			_ = h
		}
		return 0, false
	}
	aliases, dropped := 0, 0
	for h, owners := range byHash {
		target := int64(0)
		for _, cid := range owners {
			if n, ok := newID[cid]; ok {
				target = n
				break
			}
		}
		if target == 0 {
			dropped++
			continue
		}
		if existing, err := st.BookByHash(ctx, h); err == nil && existing != target {
			rep("hash %s: already points at book %d, not re-pointed to %d", h, existing, target)
			continue
		}
		if err := st.AddAlias(ctx, h, target); err != nil {
			return err
		}
		aliases++
	}
	rep("hashes: %d aliases added, %d belonged only to deleted books and were dropped", aliases, dropped)

	// ---- progress ----
	type prow struct {
		user, bsBook int64
		p            store.Progress
	}
	best := map[[2]int64]*prow{}
	unresolved := 0
	rows, err = appDB.QueryContext(ctx, `SELECT user_id, document, progress, percentage, COALESCE(device, ''), COALESCE(device_id, ''), timestamp FROM kosync_progress`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var uid int64
		var doc, prog, dev, devID, ts string
		var pct float64
		if err := rows.Scan(&uid, &doc, &prog, &pct, &dev, &devID, &ts); err != nil {
			return err
		}
		bs, ok := cwUsers[uid]
		if !ok {
			continue
		}
		var bsBook int64
		found := false
		if cid, err := strconv.ParseInt(doc, 10, 64); err == nil {
			bsBook, found = resolveCalibre(cid)
		} else if len(doc) == 32 {
			if n, err := st.BookByHash(ctx, doc); err == nil {
				bsBook, found = n, true
			}
		}
		if !found {
			unresolved++
			rep("progress: user %q document %q matches no book, dropped", bs, doc)
			continue
		}
		if pct > 1 {
			pct /= 100
		}
		t := parseCWTime(ts)
		r := &prow{user: bsUsers[bs].ID, bsBook: bsBook, p: store.Progress{Progress: prog, Percentage: pct, Device: dev, DeviceID: devID, Timestamp: t.Unix()}}
		key := [2]int64{r.user, bsBook}
		if cur := best[key]; cur == nil || cur.p.Timestamp < r.p.Timestamp {
			best[key] = r
		}
	}
	rows.Close()
	// Write under the book's current hash so GetProgress finds it from any alias.
	hashOf := map[int64]string{}
	for cid, n := range newID {
		hashOf[n] = fileHash[cid]
	}
	for _, r := range best {
		r.p.Document = hashOf[r.bsBook]
		if _, err := st.PutProgress(ctx, r.user, r.p); err != nil {
			return err
		}
	}
	rep("progress: %d rows written, %d unresolved", len(best), unresolved)

	// ---- status ---- (after progress, so an explicit status wins over derivation)
	statuses := 0
	rows, err = appDB.QueryContext(ctx, `SELECT user_id, book_id, read_status FROM book_read_link`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var uid, bid int64
		var rs int
		rows.Scan(&uid, &bid, &rs)
		bs, ok := cwUsers[uid]
		if !ok {
			continue
		}
		n, ok := resolveCalibre(bid)
		if !ok {
			continue
		}
		var status string
		switch rs {
		case 1:
			status = store.StatusFinished
		case 2, 3, 4:
			status = store.StatusReading
		default:
			continue
		}
		if err := st.SetStatus(ctx, bsUsers[bs].ID, n, status); err != nil {
			return err
		}
		statuses++
	}
	rows.Close()
	rep("status: %d rows written", statuses)

	// ---- shelves ----
	for cw, shelfName := range o.Shelves {
		bs := o.Users[cw]
		var cwID int64
		for id, name := range cwUsers {
			if name == bs {
				cwID = id
			}
		}
		var shelfID int64
		err := appDB.QueryRowContext(ctx, `SELECT id FROM shelf WHERE user_id = ? AND name = ?`, cwID, shelfName).Scan(&shelfID)
		if err != nil {
			rep("shelf %q for %q: not found", shelfName, cw)
			continue
		}
		n := 0
		srows, _ := appDB.QueryContext(ctx, `SELECT book_id FROM book_shelf_link WHERE shelf = ?`, shelfID)
		for srows.Next() {
			var bid int64
			srows.Scan(&bid)
			if bsID, ok := resolveCalibre(bid); ok {
				if err := st.SetShelf(ctx, bsUsers[bs].ID, bsID, true); err != nil {
					return err
				}
				n++
			}
		}
		srows.Close()
		rep("shelf %q for %q: %d books", shelfName, cw, n)
	}
	other, _ := appDB.QueryContext(ctx, `SELECT s.name, u.name FROM shelf s JOIN user u ON u.id = s.user_id`)
	for other.Next() {
		var sname, uname string
		other.Scan(&sname, &uname)
		if o.Shelves[uname] != sname {
			rep("shelf %q of %q: not carried over", sname, uname)
		}
	}
	other.Close()
	rep("done: %s", o.Out)
	return nil
}

func checkEmpty(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return os.MkdirAll(dir, 0o700)
	}
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s is not empty", dir)
	}
	return nil
}

func openRO(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	// The export may carry a -wal file with recent changes; SQLite applies it
	// on open. mode=ro still allows that when the -shm can be created.
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return db, nil
}

func requireColumns(db *sql.DB, table string, cols ...string) error {
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return err
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var n string
		rows.Scan(&n)
		have[n] = true
	}
	if len(have) == 0 {
		return fmt.Errorf("table %s is missing", table)
	}
	for _, c := range cols {
		if !have[c] {
			return fmt.Errorf("table %s has no column %s", table, c)
		}
	}
	return nil
}

func queryStrings(ctx context.Context, db *sql.DB, q string, args ...any) []string {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if rows.Scan(&s) == nil && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func containsID(xs []int64, x int64) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// parseCWTime reads CWNG's "2026-07-08 13:22:54.823404" timestamps.
func parseCWTime(s string) time.Time {
	for _, layout := range []string{"2006-01-02 15:04:05.999999", "2006-01-02 15:04:05", time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Now()
}

func stripHTML(s string) string {
	var b strings.Builder
	in := false
	for _, r := range s {
		switch {
		case r == '<':
			in = true
		case r == '>':
			in = false
		case !in:
			b.WriteRune(r)
		}
	}
	out := strings.ReplaceAll(b.String(), "&amp;", "&")
	out = strings.ReplaceAll(out, "&lt;", "<")
	out = strings.ReplaceAll(out, "&gt;", ">")
	out = strings.ReplaceAll(out, "&quot;", `"`)
	out = strings.ReplaceAll(out, "&#39;", "'")
	return strings.TrimSpace(out)
}

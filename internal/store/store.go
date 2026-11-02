// Package store is the SQLite database: all metadata and all per-user state
// (ADR 0003). File contents live next to it under the library directory and
// are addressed by book ID.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("not found")

type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// One connection: SQLite serialises writers anyway, and a single
	// connection avoids SQLITE_BUSY between our own statements.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return &Store{db: db}, nil
}

// migrate applies the migrations the database has not seen yet.
func migrate(db *sql.DB) error {
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	for i := version; i < len(migrations); i++ {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(migrations[i]); err != nil {
			return err
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Close() error { return s.db.Close() }

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// ---- users --------------------------------------------------------------

type User struct {
	ID   int64
	Name string
}

func (s *Store) UserByName(ctx context.Context, name string) (*User, error) {
	u := &User{}
	err := s.db.QueryRowContext(ctx, `SELECT id, name FROM users WHERE name = ?`, name).Scan(&u.ID, &u.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

func (s *Store) UserByID(ctx context.Context, id int64) (*User, error) {
	u := &User{}
	err := s.db.QueryRowContext(ctx, `SELECT id, name FROM users WHERE id = ?`, id).Scan(&u.ID, &u.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

// EnsureUser returns the user, creating it at first sight (ADR 0010).
func (s *Store) EnsureUser(ctx context.Context, name string) (*User, error) {
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO users(name, created) VALUES (?, ?)`, name, now()); err != nil {
		return nil, err
	}
	return s.UserByName(ctx, name)
}

// ---- books --------------------------------------------------------------

type Book struct {
	ID          int64
	Title       string
	Authors     []string
	Series      string
	SeriesIndex *float64
	Publisher   string
	PubDate     string
	Language    string
	ISBN        string
	Description string
	Identifiers map[string]string
	FileSize    int64
	FileHash    string
	HasCover    bool
	HasThumb    bool
	Created     time.Time
	Updated     time.Time

	// Per-user fields, filled by the list queries when a user is given.
	Status   string
	OnShelf  bool
	Progress float64

	// Clippings is filled for the book page only.
	Clippings []Clipping
}

func (b *Book) AuthorLine() string { return strings.Join(b.Authors, ", ") }

// SortTitle moves a leading article to the end, English and German only.
func SortTitle(title string) string {
	t := strings.TrimSpace(title)
	lower := strings.ToLower(t)
	for _, a := range []string{"the ", "a ", "an ", "der ", "die ", "das ", "ein ", "eine "} {
		if strings.HasPrefix(lower, a) && len(t) > len(a) {
			return t[len(a):] + ", " + t[:len(a)-1]
		}
	}
	return t
}

const bookCols = `b.id, b.title, b.series, b.series_index, b.publisher, b.pubdate, b.language, b.isbn,
	b.description, b.identifiers, b.file_size, b.file_hash, b.has_cover, b.has_thumb, b.created, b.updated`

func scanBook(row interface{ Scan(...any) error }, extra ...any) (*Book, error) {
	b := &Book{}
	var idents, created, updated string
	var si sql.NullFloat64
	var hasCover, hasThumb int
	dest := []any{&b.ID, &b.Title, &b.Series, &si, &b.Publisher, &b.PubDate, &b.Language, &b.ISBN,
		&b.Description, &idents, &b.FileSize, &b.FileHash, &hasCover, &hasThumb, &created, &updated}
	dest = append(dest, extra...)
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	if si.Valid {
		v := si.Float64
		b.SeriesIndex = &v
	}
	b.HasCover, b.HasThumb = hasCover == 1, hasThumb == 1
	b.Created, _ = time.Parse(time.RFC3339, created)
	b.Updated, _ = time.Parse(time.RFC3339, updated)
	_ = json.Unmarshal([]byte(idents), &b.Identifiers)
	if b.Identifiers == nil {
		b.Identifiers = map[string]string{}
	}
	return b, nil
}

func (s *Store) loadAuthors(ctx context.Context, books []*Book) error {
	if len(books) == 0 {
		return nil
	}
	byID := map[int64]*Book{}
	ids := make([]string, 0, len(books))
	for _, b := range books {
		byID[b.ID] = b
		ids = append(ids, fmt.Sprint(b.ID))
	}
	rows, err := s.db.QueryContext(ctx, `SELECT book_id, name FROM book_authors WHERE book_id IN (`+strings.Join(ids, ",")+`) ORDER BY book_id, position`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return err
		}
		byID[id].Authors = append(byID[id].Authors, name)
	}
	return rows.Err()
}

func (s *Store) Book(ctx context.Context, id int64) (*Book, error) {
	b, err := scanBook(s.db.QueryRowContext(ctx, `SELECT `+bookCols+` FROM books b WHERE b.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return b, s.loadAuthors(ctx, []*Book{b})
}

// BookForUser is Book plus the user's status, shelf flag and furthest progress.
func (s *Store) BookForUser(ctx context.Context, id, userID int64) (*Book, error) {
	b, err := s.Book(ctx, id)
	if err != nil {
		return nil, err
	}
	var status sql.NullString
	var onShelf int
	var pct sql.NullFloat64
	err = s.db.QueryRowContext(ctx, `SELECT
		(SELECT status FROM read_status WHERE user_id = ? AND book_id = b.id),
		EXISTS(SELECT 1 FROM shelf WHERE user_id = ? AND book_id = b.id),
		(SELECT MAX(p.percentage) FROM progress p JOIN document_alias a ON a.hash = p.document WHERE p.user_id = ? AND a.book_id = b.id)
		FROM books b WHERE b.id = ?`, userID, userID, userID, id).Scan(&status, &onShelf, &pct)
	if err != nil {
		return nil, err
	}
	b.Status = status.String
	if b.Status == "" {
		b.Status = StatusUnread
	}
	b.OnShelf = onShelf == 1
	b.Progress = pct.Float64
	return b, nil
}

// ListQuery selects books. Zero values mean no filter.
type ListQuery struct {
	UserID  int64
	Search  string // substring of title or author
	Author  string // exact author name
	Status  string // unread, reading, finished
	Shelf   bool   // only the user's shelf
	OrderBy string // "recent" (default, newest added), "activity" (the user's last sync) or "title"
	Limit   int
	Offset  int
}

func (s *Store) ListBooks(ctx context.Context, q ListQuery) (books []*Book, total int, err error) {
	var where []string
	var args []any
	if q.Search != "" {
		like := "%" + strings.ToLower(q.Search) + "%"
		where = append(where, `(LOWER(b.title) LIKE ? OR LOWER(b.series) LIKE ? OR EXISTS(SELECT 1 FROM book_authors a WHERE a.book_id = b.id AND LOWER(a.name) LIKE ?))`)
		args = append(args, like, like, like)
	}
	if q.Author != "" {
		where = append(where, `EXISTS(SELECT 1 FROM book_authors a WHERE a.book_id = b.id AND a.name = ?)`)
		args = append(args, q.Author)
	}
	if q.Status != "" {
		if q.Status == StatusUnread {
			where = append(where, `COALESCE((SELECT status FROM read_status r WHERE r.user_id = ? AND r.book_id = b.id), 'unread') = 'unread'`)
		} else {
			where = append(where, `(SELECT status FROM read_status r WHERE r.user_id = ? AND r.book_id = b.id) = '`+q.Status+`'`)
		}
		args = append(args, q.UserID)
	}
	if q.Shelf {
		where = append(where, `EXISTS(SELECT 1 FROM shelf s WHERE s.user_id = ? AND s.book_id = b.id)`)
		args = append(args, q.UserID)
	}
	cond := ""
	if len(where) > 0 {
		cond = " WHERE " + strings.Join(where, " AND ")
	}
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM books b`+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	order := " ORDER BY b.created DESC, b.id DESC"
	var orderArgs []any
	switch q.OrderBy {
	case "title":
		order = " ORDER BY b.sort_title COLLATE NOCASE, b.id"
	case "activity":
		// The user's last sync for the book, newest first; books never
		// synced follow, newest added first.
		lastSync := `(SELECT MAX(p.timestamp) FROM progress p JOIN document_alias a ON a.hash = p.document WHERE p.user_id = ? AND a.book_id = b.id)`
		order = ` ORDER BY ` + lastSync + ` IS NULL, ` + lastSync + ` DESC, b.created DESC, b.id DESC`
		orderArgs = []any{q.UserID, q.UserID}
	}
	limit := ""
	if q.Limit > 0 {
		limit = fmt.Sprintf(" LIMIT %d OFFSET %d", q.Limit, q.Offset)
	}
	userArgs := append([]any{q.UserID, q.UserID, q.UserID}, args...)
	userArgs = append(userArgs, orderArgs...)
	rows, err := s.db.QueryContext(ctx, `SELECT `+bookCols+`,
		COALESCE((SELECT status FROM read_status r WHERE r.user_id = ? AND r.book_id = b.id), 'unread'),
		EXISTS(SELECT 1 FROM shelf s WHERE s.user_id = ? AND s.book_id = b.id),
		COALESCE((SELECT MAX(p.percentage) FROM progress p JOIN document_alias a ON a.hash = p.document WHERE p.user_id = ? AND a.book_id = b.id), 0)
		FROM books b`+cond+order+limit, userArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var onShelf int
		var pct float64
		b, err := scanBook(rows, &status, &onShelf, &pct)
		if err != nil {
			return nil, 0, err
		}
		b.Status, b.OnShelf, b.Progress = status, onShelf == 1, pct
		books = append(books, b)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return books, total, s.loadAuthors(ctx, books)
}

type AuthorCount struct {
	Name  string
	Count int
}

func (s *Store) Authors(ctx context.Context) ([]AuthorCount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, COUNT(*) FROM book_authors GROUP BY name ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuthorCount
	for rows.Next() {
		var a AuthorCount
		if err := rows.Scan(&a.Name, &a.Count); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// InsertBook creates the row and its first alias. The caller has already
// placed the file (ADR 0004).
func (s *Store) InsertBook(ctx context.Context, b *Book) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	idents, _ := json.Marshal(b.Identifiers)
	if b.Identifiers == nil {
		idents = []byte("{}")
	}
	ts := now()
	res, err := tx.ExecContext(ctx, `INSERT INTO books(title, sort_title, series, series_index, publisher, pubdate, language, isbn, description, identifiers, file_size, file_hash, has_cover, has_thumb, created, updated)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		b.Title, SortTitle(b.Title), b.Series, nullFloat(b.SeriesIndex), b.Publisher, b.PubDate, b.Language, b.ISBN, b.Description, string(idents),
		b.FileSize, b.FileHash, boolInt(b.HasCover), boolInt(b.HasThumb), orNow(b.Created, ts), ts)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	if err := replaceAuthors(ctx, tx, id, b.Authors); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO document_alias(hash, book_id) VALUES (?, ?)`, b.FileHash, id); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// UpdateBook changes metadata only; file fields are not touched (ADR 0004).
func (s *Store) UpdateBook(ctx context.Context, b *Book) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	idents, _ := json.Marshal(b.Identifiers)
	if _, err := tx.ExecContext(ctx, `UPDATE books SET title = ?, sort_title = ?, series = ?, series_index = ?, publisher = ?, pubdate = ?, language = ?, isbn = ?, description = ?, identifiers = ?, updated = ? WHERE id = ?`,
		b.Title, SortTitle(b.Title), b.Series, nullFloat(b.SeriesIndex), b.Publisher, b.PubDate, b.Language, b.ISBN, b.Description, string(idents), now(), b.ID); err != nil {
		return err
	}
	if err := replaceAuthors(ctx, tx, b.ID, b.Authors); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SetCoverFlags(ctx context.Context, id int64, hasCover, hasThumb bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE books SET has_cover = ?, has_thumb = ?, updated = ? WHERE id = ?`, boolInt(hasCover), boolInt(hasThumb), now(), id)
	return err
}

func (s *Store) DeleteBook(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM books WHERE id = ?`, id)
	return err
}

func replaceAuthors(ctx context.Context, tx *sql.Tx, id int64, authors []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM book_authors WHERE book_id = ?`, id); err != nil {
		return err
	}
	for i, a := range authors {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO book_authors(book_id, position, name) VALUES (?, ?, ?)`, id, i, a); err != nil {
			return err
		}
	}
	return nil
}

// ---- aliases ------------------------------------------------------------

func (s *Store) AddAlias(ctx context.Context, hash string, bookID int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO document_alias(hash, book_id) VALUES (?, ?)`, hash, bookID)
	return err
}

// BookByHash resolves a kosync document to a book, or ErrNotFound.
func (s *Store) BookByHash(ctx context.Context, hash string) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT book_id FROM document_alias WHERE hash = ?`, hash).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}

// ---- progress and status --------------------------------------------------

const (
	StatusUnread   = "unread"
	StatusReading  = "reading"
	StatusFinished = "finished"
)

// FinishedAt is the percentage at which a book counts as finished (ADR 0008).
const FinishedAt = 0.98

type Progress struct {
	Document   string  `json:"document"`
	Progress   string  `json:"progress"`
	Percentage float64 `json:"percentage"`
	Device     string  `json:"device"`
	DeviceID   string  `json:"device_id"`
	Timestamp  int64   `json:"timestamp"`

	// Position is CrossPoint's rich position (ADR 0013), nil from plain clients.
	Position *Position `json:"position,omitempty"`
	// Meta is what the client knows about the document, stored by PutProgress.
	Meta *DocumentMeta `json:"-"`
}

// Position is CrossPoint's rich position. The page fields depend on the
// reader's layout, so it only means something for the file it was sent from.
type Position struct {
	PctQ   uint32  `json:"pctQ"`
	Spine  uint16  `json:"spine"`
	Page   uint16  `json:"page"`
	Pages  uint16  `json:"pages"`
	Para   *uint16 `json:"para,omitempty"`
	LI     *uint16 `json:"li,omitempty"`
	Anchor string  `json:"anchor,omitempty"`
	XPath  string  `json:"xpath,omitempty"`
}

// DocumentMeta is the bibliographic data a client sends with its progress.
// Extra is a JSON object of the fields without a column of their own, such as
// a CrossPoint plugin's sidecar IDs.
type DocumentMeta struct {
	Filename    string
	Title       string
	Authors     string
	ISBN        string
	ASIN        string
	Series      string
	SeriesIndex *float64
	Extra       string
}

// PutProgress stores the row and derives the read status (ADR 0008). It
// returns the stored timestamp.
func (s *Store) PutProgress(ctx context.Context, userID int64, p Progress) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if p.Timestamp == 0 {
		p.Timestamp = time.Now().Unix()
	}
	// The row is shared by the user's devices, so a write without a position
	// clears the old one: it would describe somewhere else in the book.
	var position sql.NullString
	if p.Position != nil {
		b, err := json.Marshal(p.Position)
		if err != nil {
			return 0, err
		}
		position = sql.NullString{String: string(b), Valid: true}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO progress(user_id, document, progress, percentage, device, device_id, timestamp, position) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, document) DO UPDATE SET progress = excluded.progress, percentage = excluded.percentage, device = excluded.device, device_id = excluded.device_id, timestamp = excluded.timestamp, position = excluded.position`,
		userID, p.Document, p.Progress, p.Percentage, p.Device, p.DeviceID, p.Timestamp, position); err != nil {
		return 0, err
	}
	if p.Meta != nil {
		m := p.Meta
		// A field the client left out keeps its stored value.
		if _, err := tx.ExecContext(ctx, `INSERT INTO document_meta(user_id, document, filename, title, authors, isbn, asin, series, series_index, extra, updated)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(user_id, document) DO UPDATE SET
				filename = COALESCE(NULLIF(excluded.filename, ''), filename),
				title = COALESCE(NULLIF(excluded.title, ''), title),
				authors = COALESCE(NULLIF(excluded.authors, ''), authors),
				isbn = COALESCE(NULLIF(excluded.isbn, ''), isbn),
				asin = COALESCE(NULLIF(excluded.asin, ''), asin),
				series = COALESCE(NULLIF(excluded.series, ''), series),
				series_index = COALESCE(excluded.series_index, series_index),
				extra = COALESCE(NULLIF(excluded.extra, ''), extra),
				updated = excluded.updated`,
			userID, p.Document, m.Filename, m.Title, m.Authors, m.ISBN, m.ASIN, m.Series, m.SeriesIndex, m.Extra, now()); err != nil {
			return 0, err
		}
	}
	var bookID int64
	err = tx.QueryRowContext(ctx, `SELECT book_id FROM document_alias WHERE hash = ?`, p.Document).Scan(&bookID)
	if err == nil {
		if err := deriveStatus(ctx, tx, userID, bookID, p.Percentage); err != nil {
			return 0, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	return p.Timestamp, tx.Commit()
}

func deriveStatus(ctx context.Context, tx *sql.Tx, userID, bookID int64, pct float64) error {
	var cur string
	err := tx.QueryRowContext(ctx, `SELECT status FROM read_status WHERE user_id = ? AND book_id = ?`, userID, bookID).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		cur = StatusUnread
	} else if err != nil {
		return err
	}
	next := cur
	switch cur {
	case StatusUnread:
		next = StatusReading
		if pct >= FinishedAt {
			next = StatusFinished
		}
	case StatusReading:
		if pct >= FinishedAt {
			next = StatusFinished
		}
	}
	if next == cur {
		return nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO read_status(user_id, book_id, status, updated) VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id, book_id) DO UPDATE SET status = excluded.status, updated = excluded.updated`, userID, bookID, next, now())
	return err
}

// GetProgress returns the newest row among all aliases of the document's
// book, or the row for the document itself when it matches no book (ADR 0006).
// A rich position comes back only for the hash it was written under: another
// alias is another file, which syncs on percentage only.
func (s *Store) GetProgress(ctx context.Context, userID int64, document string) (*Progress, error) {
	p := &Progress{}
	var position sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT p.document, p.progress, p.percentage, p.device, p.device_id, p.timestamp, p.position FROM progress p
		WHERE p.user_id = ? AND `+sameBook("p.document")+`
		ORDER BY p.timestamp DESC LIMIT 1`, userID, document, document).Scan(&p.Document, &p.Progress, &p.Percentage, &p.Device, &p.DeviceID, &p.Timestamp, &position)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if position.Valid && p.Document == document {
		p.Position = &Position{}
		if err := json.Unmarshal([]byte(position.String), p.Position); err != nil {
			return nil, err
		}
	}
	// Answer under the hash the client asked about.
	p.Document = document
	return p, nil
}

func (s *Store) SetStatus(ctx context.Context, userID, bookID int64, status string) error {
	switch status {
	case StatusUnread, StatusReading, StatusFinished:
	default:
		return fmt.Errorf("invalid status %q", status)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO read_status(user_id, book_id, status, updated) VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id, book_id) DO UPDATE SET status = excluded.status, updated = excluded.updated`, userID, bookID, status, now())
	return err
}

func (s *Store) SetShelf(ctx context.Context, userID, bookID int64, on bool) error {
	var err error
	if on {
		_, err = s.db.ExecContext(ctx, `INSERT OR IGNORE INTO shelf(user_id, book_id, added) VALUES (?, ?, ?)`, userID, bookID, now())
	} else {
		_, err = s.db.ExecContext(ctx, `DELETE FROM shelf WHERE user_id = ? AND book_id = ?`, userID, bookID)
	}
	return err
}

// UnmatchedProgress lists the user's progress rows whose document matches no
// book: a sideloaded file, or a client with the wrong match method.
type Unmatched struct {
	Document  string
	Title     string
	Authors   string
	Filename  string
	Device    string
	Pct       float64
	Timestamp time.Time
}

func (s *Store) UnmatchedProgress(ctx context.Context, userID int64) ([]Unmatched, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.document, COALESCE(m.title, ''), COALESCE(m.authors, ''), COALESCE(m.filename, ''), p.device, p.percentage, p.timestamp FROM progress p
		LEFT JOIN document_alias a ON a.hash = p.document
		LEFT JOIN document_meta m ON m.user_id = p.user_id AND m.document = p.document WHERE p.user_id = ? AND a.hash IS NULL ORDER BY p.timestamp DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Unmatched
	for rows.Next() {
		var u Unmatched
		var ts int64
		if err := rows.Scan(&u.Document, &u.Title, &u.Authors, &u.Filename, &u.Device, &u.Pct, &ts); err != nil {
			return nil, err
		}
		u.Timestamp = time.Unix(ts, 0).UTC()
		out = append(out, u)
	}
	return out, rows.Err()
}

// ---- devices ------------------------------------------------------------

type Device struct {
	ID       int64
	UserID   int64
	Label    string
	Created  time.Time
	LastUsed time.Time
}

func (s *Store) AddDevice(ctx context.Context, userID int64, label, pwDigest, md5Digest string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO devices(user_id, label, pw_digest, md5_digest, created) VALUES (?, ?, ?, ?, ?)`, userID, label, pwDigest, md5Digest, now())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) Devices(ctx context.Context, userID int64) ([]Device, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, user_id, label, created, last_used FROM devices WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Device
	for rows.Next() {
		var d Device
		var c, l string
		if err := rows.Scan(&d.ID, &d.UserID, &d.Label, &c, &l); err != nil {
			return nil, err
		}
		d.Created, _ = time.Parse(time.RFC3339, c)
		d.LastUsed, _ = time.Parse(time.RFC3339, l)
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) DeleteDevice(ctx context.Context, userID, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM devices WHERE id = ? AND user_id = ?`, id, userID)
	return err
}

// DeviceDigests returns (id, pw_digest, md5_digest) for every device of the
// user, for constant-time comparison by the caller.
type DeviceDigest struct {
	ID        int64
	PwDigest  string
	Md5Digest string
}

func (s *Store) DeviceDigests(ctx context.Context, userID int64) ([]DeviceDigest, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, pw_digest, md5_digest FROM devices WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeviceDigest
	for rows.Next() {
		var d DeviceDigest
		if err := rows.Scan(&d.ID, &d.PwDigest, &d.Md5Digest); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) TouchDevice(ctx context.Context, id int64) error {
	// Once a minute per device is plenty.
	_, err := s.db.ExecContext(ctx, `UPDATE devices SET last_used = ? WHERE id = ? AND last_used < ?`, now(), id, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339))
	return err
}

// ---- sessions -----------------------------------------------------------

type Session struct {
	ID     string
	UserID int64
	CSRF   string
}

func (s *Store) CreateSession(ctx context.Context, id string, userID int64, csrf string, ttl time.Duration) error {
	t := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions(id, user_id, csrf, created, expires) VALUES (?, ?, ?, ?, ?)`, id, userID, csrf, t.Format(time.RFC3339), t.Add(ttl).Format(time.RFC3339))
	return err
}

func (s *Store) Session(ctx context.Context, id string) (*Session, error) {
	se := &Session{}
	err := s.db.QueryRowContext(ctx, `SELECT id, user_id, csrf FROM sessions WHERE id = ? AND expires > ?`, id, now()).Scan(&se.ID, &se.UserID, &se.CSRF)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return se, err
}

func (s *Store) DeleteSession(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
	return err
}

func (s *Store) ExpireSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires <= ?`, now())
	return err
}

// ---- staging ------------------------------------------------------------

type Staging struct {
	ID         string
	UserID     int64
	Filename   string
	FileHash   string
	Metadata   string // JSON
	Candidates string // JSON
	Errors     string // JSON list
	HasCover   bool
	Created    time.Time
}

func (s *Store) PutStaging(ctx context.Context, st Staging) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO staging(id, user_id, filename, file_hash, metadata, candidates, errors, has_cover, created) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		st.ID, st.UserID, st.Filename, st.FileHash, st.Metadata, st.Candidates, st.Errors, boolInt(st.HasCover), now())
	return err
}

func (s *Store) Staging(ctx context.Context, id string) (*Staging, error) {
	st := &Staging{}
	var c string
	var hc int
	err := s.db.QueryRowContext(ctx, `SELECT id, user_id, filename, file_hash, metadata, candidates, errors, has_cover, created FROM staging WHERE id = ?`, id).
		Scan(&st.ID, &st.UserID, &st.Filename, &st.FileHash, &st.Metadata, &st.Candidates, &st.Errors, &hc, &c)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	st.HasCover = hc == 1
	st.Created, _ = time.Parse(time.RFC3339, c)
	return st, err
}

func (s *Store) DeleteStaging(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM staging WHERE id = ?`, id)
	return err
}

// StaleStaging returns ids older than the given age (ADR 0004: 24 hours).
func (s *Store) StaleStaging(ctx context.Context, age time.Duration) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM staging WHERE created < ?`, time.Now().UTC().Add(-age).Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ---- helpers ------------------------------------------------------------

func nullFloat(f *float64) any {
	if f == nil {
		return nil
	}
	return *f
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func orNow(t time.Time, ts string) string {
	if t.IsZero() {
		return ts
	}
	return t.UTC().Format(time.RFC3339)
}

// Exec runs one statement; used by the importer for bulk paths.
func (s *Store) Exec(ctx context.Context, query string, args ...any) error {
	_, err := s.db.ExecContext(ctx, query, args...)
	return err
}

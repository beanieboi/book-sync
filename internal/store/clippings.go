package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// sameBook is the condition that a document column is the given hash or
// another alias of its book (ADR 0006). It takes the hash twice.
func sameBook(column string) string {
	return `(` + column + ` = ? OR ` + column + ` IN (
		SELECT a2.hash FROM document_alias a1 JOIN document_alias a2 ON a2.book_id = a1.book_id WHERE a1.hash = ?))`
}

// Clipping is a CrossPoint clipping. The page and word fields are layout
// hints kept for the device; the offsets and the text are what is portable.
type Clipping struct {
	ID              string  `json:"id"`
	Revision        int64   `json:"revision"`
	Spine           uint16  `json:"spine"`
	StartPage       uint16  `json:"start_page"`
	EndPage         uint16  `json:"end_page"`
	Pages           uint16  `json:"pages"`
	StartWord       uint16  `json:"start_word"`
	EndWord         uint16  `json:"end_word"`
	Words           uint16  `json:"words"`
	Para            *uint16 `json:"para"`
	Chapter         string  `json:"chapter"`
	Text            string  `json:"text"`
	CreatedAt       uint32  `json:"created_at"`
	LayoutSignature uint32  `json:"layout_signature"`
	StartOffset     *uint32 `json:"start_offset"`
	EndOffset       *uint32 `json:"end_offset"`
	Deleted         int     `json:"deleted"`
	UpdatedAt       int64   `json:"updated_at"`
}

const clippingCols = `id, revision, spine, start_page, end_page, pages, start_word, end_word, words, para, chapter, text, created_at, layout_signature, start_offset, end_offset, deleted, updated_at`

func scanClippings(rows *sql.Rows) ([]Clipping, error) {
	defer rows.Close()
	var out []Clipping
	for rows.Next() {
		var c Clipping
		if err := rows.Scan(&c.ID, &c.Revision, &c.Spine, &c.StartPage, &c.EndPage, &c.Pages, &c.StartWord, &c.EndWord, &c.Words,
			&c.Para, &c.Chapter, &c.Text, &c.CreatedAt, &c.LayoutSignature, &c.StartOffset, &c.EndOffset, &c.Deleted, &c.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// PutClippings applies a batch in one transaction and returns the server
// time it was applied at. A deleted clipping stays deleted: a later upload of
// its ID is dropped, not an error. A clipping is shared by all aliases of its
// book, and keeps the document it first arrived under.
func (s *Store) PutClippings(ctx context.Context, userID int64, document string, items []Clipping) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	ts := time.Now().Unix()
	for _, c := range items {
		doc := document
		var deleted int
		err := tx.QueryRowContext(ctx, `SELECT document, deleted FROM clippings WHERE user_id = ? AND id = ? AND `+sameBook("document"),
			userID, c.ID, document, document).Scan(&doc, &deleted)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
		if deleted == 1 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO clippings(user_id, document, id, revision, spine, start_page, end_page, pages, start_word, end_word, words, para, chapter, text, created_at, layout_signature, start_offset, end_offset, deleted, updated_at)
			VALUES (?, ?, ?, (SELECT COALESCE(MAX(revision), 0) + 1 FROM clippings WHERE user_id = ?), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(user_id, document, id) DO UPDATE SET revision = excluded.revision, spine = excluded.spine, start_page = excluded.start_page, end_page = excluded.end_page,
				pages = excluded.pages, start_word = excluded.start_word, end_word = excluded.end_word, words = excluded.words, para = excluded.para, chapter = excluded.chapter,
				text = excluded.text, created_at = excluded.created_at, layout_signature = excluded.layout_signature, start_offset = excluded.start_offset, end_offset = excluded.end_offset,
				deleted = excluded.deleted, updated_at = excluded.updated_at`,
			userID, doc, c.ID, userID, c.Spine, c.StartPage, c.EndPage, c.Pages, c.StartWord, c.EndWord, c.Words, c.Para, c.Chapter, c.Text,
			c.CreatedAt, c.LayoutSignature, c.StartOffset, c.EndOffset, c.Deleted, ts); err != nil {
			return 0, err
		}
	}
	return ts, tx.Commit()
}

// ClippingsSince returns the book's changes after cursor in revision order,
// tombstones included, and whether more follow.
func (s *Store) ClippingsSince(ctx context.Context, userID int64, document string, cursor int64, limit int) ([]Clipping, bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+clippingCols+` FROM clippings
		WHERE user_id = ? AND revision > ? AND `+sameBook("document")+` ORDER BY revision LIMIT ?`,
		userID, cursor, document, document, limit+1)
	if err != nil {
		return nil, false, err
	}
	out, err := scanClippings(rows)
	if err != nil {
		return nil, false, err
	}
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}

// BookClippings returns the user's live clippings of a book in reading order.
func (s *Store) BookClippings(ctx context.Context, userID, bookID int64) ([]Clipping, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+clippingCols+` FROM clippings c JOIN document_alias a ON a.hash = c.document
		WHERE c.user_id = ? AND a.book_id = ? AND c.deleted = 0 ORDER BY c.spine, c.start_offset, c.start_page, c.start_word`, userID, bookID)
	if err != nil {
		return nil, err
	}
	return scanClippings(rows)
}

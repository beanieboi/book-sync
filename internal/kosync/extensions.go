package kosync

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strconv"
	"unicode/utf8"

	"code.abwesend.com/homelab/book-sync/internal/store"
)

const (
	maxAnchor    = 48
	maxXPath     = 120
	maxMetaField = 512
	maxMetaExtra = 4096

	// syncVersion is what CrossPoint probes for before it uploads a clipping.
	syncVersion = 2

	defaultClippingPage = 50
	maxClippingPage     = 100
	maxClippingBatch    = 50
	maxClippingID       = 64
	maxClippingText     = 4096
	maxClippingChapter  = 64
	maxClippingBody     = 1 << 20
)

// parsePosition returns nil for anything but a whole, valid position.
func parsePosition(raw json.RawMessage) *store.Position {
	var w struct {
		PctQ   *uint32 `json:"pctQ"`
		Spine  *uint16 `json:"spine"`
		Page   *uint16 `json:"page"`
		Pages  *uint16 `json:"pages"`
		Para   *uint16 `json:"para"`
		LI     *uint16 `json:"li"`
		Anchor string  `json:"anchor"`
		XPath  string  `json:"xpath"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &w) != nil {
		return nil
	}
	if w.PctQ == nil || *w.PctQ > 1_000_000 || w.Spine == nil || w.Page == nil || w.Pages == nil ||
		len(w.Anchor) > maxAnchor || len(w.XPath) > maxXPath {
		return nil
	}
	return &store.Position{PctQ: *w.PctQ, Spine: *w.Spine, Page: *w.Page, Pages: *w.Pages,
		Para: w.Para, LI: w.LI, Anchor: w.Anchor, XPath: w.XPath}
}

// parseMetadata keeps what is usable field by field and returns nil when
// nothing is. All three server types may send it; only Other sends isbn, asin
// and series.
func parseMetadata(raw json.RawMessage) *store.DocumentMeta {
	var fields map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &fields) != nil || len(fields) == 0 {
		return nil
	}
	take := func(key string) string {
		v, ok := fields[key]
		if !ok {
			return ""
		}
		delete(fields, key)
		var s string
		if json.Unmarshal(v, &s) != nil || len(s) > maxMetaField {
			return ""
		}
		return s
	}
	m := &store.DocumentMeta{Filename: take("filename"), Title: take("title"), Authors: take("authors"),
		ISBN: take("isbn"), ASIN: take("asin"), Series: take("series")}
	if v, ok := fields["series_index"]; ok {
		delete(fields, "series_index")
		var f float64
		if json.Unmarshal(v, &f) == nil {
			m.SeriesIndex = &f
		}
	}
	if len(fields) > 0 {
		if b, err := json.Marshal(fields); err == nil && len(b) <= maxMetaExtra {
			m.Extra = string(b)
		}
	}
	if *m == (store.DocumentMeta{}) {
		return nil
	}
	return m
}

func validDocument(doc string) bool { return doc != "" && len(doc) <= 128 }

func (h *Handler) getClippings(w http.ResponseWriter, r *http.Request, u *store.User) {
	doc := r.PathValue("document")
	if !validDocument(doc) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"code": 2004, "message": "Field 'document' not provided."})
		return
	}
	var cursor int64
	if c := r.URL.Query().Get("cursor"); c != "" {
		var err error
		if cursor, err = strconv.ParseInt(c, 10, 64); err != nil || cursor < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"code": 2003, "message": "Invalid cursor"})
			return
		}
	}
	limit := defaultClippingPage
	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 {
		limit = min(l, maxClippingPage)
	}
	items, more, err := h.Store.ClippingsSince(r.Context(), u.ID, doc, cursor, limit)
	if err != nil {
		log.Printf("kosync: get clippings: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"code": 2000, "message": "Unknown server error"})
		return
	}
	if n := len(items); n > 0 {
		cursor = items[n-1].Revision
	}
	if items == nil {
		items = []store.Clipping{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"document": doc, "sync_version": syncVersion, "cursor": cursor, "more": more, "items": items})
}

// clippingItem is a clipping as uploaded. The field types are also the limits
// of CrossPoint's decoder, which fails a whole sync over one value out of range.
type clippingItem struct {
	ID              string  `json:"id"`
	Deleted         int     `json:"deleted"`
	Spine           *uint16 `json:"spine"`
	StartPage       uint16  `json:"start_page"`
	EndPage         uint16  `json:"end_page"`
	Pages           *uint16 `json:"pages"`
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
}

func validClippingID(id string) bool {
	if id == "" || len(id) > maxClippingID {
		return false
	}
	for i := range len(id) {
		if id[i] < '!' || id[i] > '~' {
			return false
		}
	}
	return true
}

// clipping validates the item, returning false for one to refuse.
func (c *clippingItem) clipping() (store.Clipping, bool) {
	out := store.Clipping{ID: c.ID}
	if !validClippingID(c.ID) || (c.Deleted != 0 && c.Deleted != 1) {
		return out, false
	}
	if c.Deleted == 1 {
		out.Deleted = 1
		return out, true
	}
	if c.Spine == nil || c.Text == "" || len(c.Text) > maxClippingText || !utf8.ValidString(c.Text) ||
		containsNUL(c.Text) || containsNUL(c.Chapter) || (c.StartOffset == nil) != (c.EndOffset == nil) {
		return out, false
	}
	if c.StartOffset != nil && (*c.StartOffset >= *c.EndOffset || *c.EndOffset == 1<<32-1) {
		return out, false
	}
	out.Spine, out.StartPage, out.EndPage, out.Pages = *c.Spine, c.StartPage, c.EndPage, 1
	if c.Pages != nil {
		out.Pages = *c.Pages
	}
	out.StartWord, out.EndWord, out.Words, out.Para = c.StartWord, c.EndWord, c.Words, c.Para
	out.Text, out.CreatedAt, out.LayoutSignature = c.Text, c.CreatedAt, c.LayoutSignature
	out.StartOffset, out.EndOffset = c.StartOffset, c.EndOffset
	out.Chapter = truncateRunes(c.Chapter, maxClippingChapter)
	return out, true
}

func containsNUL(s string) bool {
	for i := range len(s) {
		if s[i] == 0 {
			return true
		}
	}
	return false
}

func truncateRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

func (h *Handler) putClippings(w http.ResponseWriter, r *http.Request, u *store.User) {
	doc := r.PathValue("document")
	invalid := func() {
		writeJSON(w, http.StatusBadRequest, map[string]any{"code": 2003, "message": "Invalid request"})
	}
	if !validDocument(doc) {
		invalid()
		return
	}
	var req struct {
		Items []clippingItem `json:"items"`
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxClippingBody))
	if err != nil || json.Unmarshal(body, &req) != nil || len(req.Items) == 0 || len(req.Items) > maxClippingBatch {
		invalid()
		return
	}
	items := make([]store.Clipping, 0, len(req.Items))
	for i := range req.Items {
		c, ok := req.Items[i].clipping()
		if !ok {
			invalid()
			return
		}
		items = append(items, c)
	}
	until, err := h.Store.PutClippings(r.Context(), u.ID, doc, items)
	if err != nil {
		log.Printf("kosync: put clippings: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"code": 2000, "message": "Unknown server error"})
		return
	}
	// accepted counts an upload refused by a tombstone too: CrossPoint treats
	// anything less as a failure and would retry it forever.
	writeJSON(w, http.StatusOK, map[string]any{"until": until, "accepted": len(items)})
}

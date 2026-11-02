// Package kosync implements the KOReader sync protocol (ADR 0007), as spoken
// by KOReader's kosync plugin and CrossPoint, and the CrossPoint extensions to
// it (ADR 0013): rich positions, metadata and clippings.
package kosync

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"

	"code.abwesend.com/homelab/book-sync/internal/auth"
	"code.abwesend.com/homelab/book-sync/internal/store"
)

const mediaType = "application/vnd.koreader.v1+json"

type Handler struct {
	Store   *store.Store
	Devices auth.Devices
}

// Mount registers the routes under prefix, usually "/kosync".
func (h *Handler) Mount(mux *http.ServeMux, prefix string) {
	mux.HandleFunc("POST "+prefix+"/users/create", h.create)
	mux.HandleFunc("GET "+prefix+"/users/auth", h.authed(h.authorize))
	mux.HandleFunc("PUT "+prefix+"/syncs/progress", h.authed(h.putProgress))
	mux.HandleFunc("GET "+prefix+"/syncs/progress/{document}", h.authed(h.getProgress))
	mux.HandleFunc("GET "+prefix+"/api/v1/clippings/{document}", h.authed(h.getClippings))
	mux.HandleFunc("PUT "+prefix+"/api/v1/clippings/{document}", h.authed(h.putClippings))
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", mediaType)
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// create always refuses: accounts come from OIDC (ADR 0010). 402 is what
// the reference server answers for an existing user, and both clients show
// it as "user exists".
func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusPaymentRequired, map[string]any{"code": 2002, "message": "Username is already registered."})
}

func (h *Handler) authed(next func(http.ResponseWriter, *http.Request, *store.User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := h.Devices.FromRequest(r.Context(), r)
		if u == nil {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"code": 2001, "message": "Unauthorized"})
			return
		}
		next(w, r, u)
	}
}

func (h *Handler) authorize(w http.ResponseWriter, r *http.Request, u *store.User) {
	writeJSON(w, http.StatusOK, map[string]string{"authorized": "OK", "username": u.Name})
}

func (h *Handler) putProgress(w http.ResponseWriter, r *http.Request, u *store.User) {
	// The extensions stay raw here: a bad one must not cost the client its sync.
	var req struct {
		store.Progress
		Position json.RawMessage `json:"position"`
		Metadata json.RawMessage `json:"metadata"`
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil || json.Unmarshal(body, &req) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"code": 2003, "message": "Invalid request"})
		return
	}
	p := req.Progress
	p.Position = parsePosition(req.Position)
	p.Meta = parseMetadata(req.Metadata)
	p.Document = strings.TrimSpace(p.Document)
	if p.Document == "" || len(p.Document) > 128 || p.Progress == "" || len(p.Progress) > 4096 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"code": 2003, "message": "Invalid request"})
		return
	}
	if p.Percentage < 0 || p.Percentage > 1 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"code": 2003, "message": "percentage must be between 0 and 1"})
		return
	}
	if len(p.Device) > 256 || len(p.DeviceID) > 256 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"code": 2003, "message": "Invalid request"})
		return
	}
	p.Timestamp = 0 // the server's clock, as the reference server does
	ts, err := h.Store.PutProgress(r.Context(), u.ID, p)
	if err != nil {
		log.Printf("kosync: put progress: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"code": 2000, "message": "Unknown server error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"document": p.Document, "timestamp": ts})
}

func (h *Handler) getProgress(w http.ResponseWriter, r *http.Request, u *store.User) {
	doc := r.PathValue("document")
	p, err := h.Store.GetProgress(r.Context(), u.ID, doc)
	if err == store.ErrNotFound {
		// The reference server answers 200 with an empty object.
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	if err != nil {
		log.Printf("kosync: get progress: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"code": 2000, "message": "Unknown server error"})
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// Package web is the server-rendered interface (ADR 0011) and the glue that
// mounts OPDS and kosync next to it.
package web

import (
	"context"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"strings"
	"time"

	"code.abwesend.com/homelab/book-sync/internal/auth"
	"code.abwesend.com/homelab/book-sync/internal/library"
	"code.abwesend.com/homelab/book-sync/internal/meta"
	"code.abwesend.com/homelab/book-sync/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static/*
var staticFS embed.FS

type Server struct {
	Store   *store.Store
	Library *library.Library
	Lookup  meta.Lookup
	OIDC    *auth.OIDC
	Allowed auth.Allowed
	// DevUser, when set and OIDC is off, logs every request in as this
	// user. For local development only.
	DevUser string

	tmpl *template.Template
}

const sessionCookie = "book_sync_session"
const sessionTTL = 30 * 24 * time.Hour

func (s *Server) Handler() http.Handler {
	s.tmpl = template.Must(template.New("").Funcs(template.FuncMap{
		"pct": func(f float64) string { return fmt.Sprintf("%.0f%%", f*100) },
		"fmtTime": func(t time.Time) string {
			if t.IsZero() {
				return "never"
			}
			return t.Local().Format("2006-01-02 15:04")
		},
		"join":  strings.Join,
		"lines": func(xs []string) string { return strings.Join(xs, "\n") },
		"seq": func(n int) []int {
			out := make([]int, n)
			for i := range out {
				out[i] = i + 1
			}
			return out
		},
		"add": func(a, b int) int { return a + b },
		"sub": func(a, b int) int { return a - b },
		"div": func(a int64, b float64) float64 { return float64(a) / b },
		"dict": func(kv ...any) map[string]any {
			m := map[string]any{}
			for i := 0; i+1 < len(kv); i += 2 {
				m[kv[i].(string)] = kv[i+1]
			}
			return m
		},
	}).ParseFS(templateFS, "templates/*.html"))

	if s.Allowed == nil {
		s.Allowed = auth.Allowed{}
	}
	if s.DevUser != "" && !s.OIDC.Enabled() {
		s.Allowed[s.DevUser] = true
	}

	mux := http.NewServeMux()
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", cacheForever(http.FileServer(http.FS(static)))))

	mux.HandleFunc("GET /login", s.login)
	mux.HandleFunc("GET /auth/callback", s.callback)
	mux.HandleFunc("POST /logout", s.logout)

	mux.HandleFunc("GET /{$}", s.withUser(s.library))
	mux.HandleFunc("GET /books/{id}", s.withUser(s.book))
	mux.HandleFunc("GET /books/{id}/{what}", s.withUser(s.file))
	mux.HandleFunc("POST /books/{id}/status", s.withUser(s.csrf(s.setStatus)))
	mux.HandleFunc("POST /books/{id}/shelf", s.withUser(s.csrf(s.setShelf)))
	mux.HandleFunc("POST /books/{id}/delete", s.withUser(s.csrf(s.deleteBook)))
	mux.HandleFunc("GET /books/{id}/edit", s.withUser(s.editForm))
	mux.HandleFunc("POST /books/{id}/edit", s.withUser(s.csrf(s.editSave)))
	mux.HandleFunc("POST /books/{id}/lookup", s.withUser(s.csrf(s.editLookup)))
	mux.HandleFunc("GET /upload", s.withUser(s.uploadForm))
	mux.HandleFunc("POST /upload", s.withUser(s.upload)) // checks csrf itself: streamed multipart
	mux.HandleFunc("GET /upload/{sid}", s.withUser(s.review))
	mux.HandleFunc("GET /upload/{sid}/cover", s.withUser(s.stagingCover))
	mux.HandleFunc("POST /upload/{sid}", s.withUser(s.csrf(s.commit)))
	mux.HandleFunc("POST /upload/{sid}/discard", s.withUser(s.csrf(s.discard)))
	mux.HandleFunc("GET /devices", s.withUser(s.devices))
	mux.HandleFunc("POST /devices", s.withUser(s.csrf(s.addDevice)))
	mux.HandleFunc("POST /devices/{id}/revoke", s.withUser(s.csrf(s.revokeDevice)))

	return mux
}

func cacheForever(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		h.ServeHTTP(w, r)
	})
}

// ---- sessions -------------------------------------------------------------

type ctxKey int

const (
	keyUser ctxKey = iota
	keySession
)

type page struct {
	User  *store.User
	CSRF  string
	Flash string
	Data  any
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, data any) {
	p := page{Data: data}
	if u, ok := r.Context().Value(keyUser).(*store.User); ok {
		p.User = u
	}
	if se, ok := r.Context().Value(keySession).(*store.Session); ok {
		p.CSRF = se.CSRF
	}
	if c, err := r.Cookie("flash"); err == nil && c.Value != "" {
		p.Flash = c.Value
		http.SetCookie(w, &http.Cookie{Name: "flash", Path: "/", MaxAge: -1})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl.ExecuteTemplate(w, name, p); err != nil {
		log.Printf("web: template %s: %v", name, err)
	}
}

func flash(w http.ResponseWriter, msg string) {
	http.SetCookie(w, &http.Cookie{Name: "flash", Value: strings.ReplaceAll(msg, ";", ","), Path: "/", MaxAge: 60, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func (s *Server) currentSession(r *http.Request) (*store.Session, *store.User) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil, nil
	}
	se, err := s.Store.Session(r.Context(), c.Value)
	if err != nil {
		return nil, nil
	}
	u, err := s.Store.UserByID(r.Context(), se.UserID)
	if err != nil || !s.Allowed.Permits(u.Name) {
		return nil, nil
	}
	return se, u
}

func (s *Server) withUser(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		se, u := s.currentSession(r)
		if u == nil && !s.OIDC.Enabled() && s.DevUser != "" {
			// Development: create the user and a session on the spot.
			du, err := s.Store.EnsureUser(r.Context(), s.DevUser)
			if err == nil {
				s.startSession(w, r, du)
				http.Redirect(w, r, r.URL.RequestURI(), http.StatusSeeOther)
				return
			}
		}
		if u == nil {
			if r.Method != http.MethodGet {
				http.Error(w, "login required", http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/login?next="+urlQueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
			return
		}
		ctx := context.WithValue(r.Context(), keyUser, u)
		ctx = context.WithValue(ctx, keySession, se)
		next(w, r.WithContext(ctx))
	}
}

func (s *Server) csrf(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		se := r.Context().Value(keySession).(*store.Session)
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			_ = r.ParseMultipartForm(32 << 20)
		} else {
			_ = r.ParseForm()
		}
		if r.FormValue("csrf") != se.CSRF {
			http.Error(w, "bad csrf token", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request, u *store.User) {
	id := auth.RandomToken()
	if err := s.Store.CreateSession(r.Context(), id, u.ID, auth.RandomToken(), sessionTTL); err != nil {
		log.Printf("web: session: %v", err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: id, Path: "/", MaxAge: int(sessionTTL.Seconds()),
		HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteLaxMode,
	})
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

// baseURL derives the external origin from the ingress headers (runtime ADR
// 0007 says they may be trusted) or the request itself.
func baseURL(r *http.Request) string {
	scheme := "http"
	if isHTTPS(r) {
		scheme = "https"
	}
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	return scheme + "://" + host
}

func user(r *http.Request) *store.User { return r.Context().Value(keyUser).(*store.User) }

// ---- login ------------------------------------------------------------------

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.OIDC.Enabled() {
		http.Error(w, "login is not configured: set OIDC_ISSUER, OIDC_CLIENT_ID and OIDC_CLIENT_SECRET", http.StatusServiceUnavailable)
		return
	}
	next := r.URL.Query().Get("next")
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") {
		next = "/"
	}
	u, err := s.OIDC.Start(r.Context(), baseURL(r)+"/auth/callback", next)
	if err != nil {
		log.Printf("web: oidc start: %v", err)
		http.Error(w, "login is unavailable: "+err.Error(), http.StatusBadGateway)
		return
	}
	http.Redirect(w, r, u, http.StatusSeeOther)
}

func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		http.Error(w, "login refused: "+e+" "+q.Get("error_description"), http.StatusForbidden)
		return
	}
	claims, next, err := s.OIDC.Finish(r.Context(), q.Get("state"), q.Get("code"))
	if err != nil {
		log.Printf("web: oidc finish: %v", err)
		http.Error(w, "login failed: "+err.Error(), http.StatusForbidden)
		return
	}
	if claims.PreferredUsername == "" {
		http.Error(w, "login failed: the ID token has no preferred_username (is the profile scope granted?)", http.StatusForbidden)
		return
	}
	if !s.Allowed.Permits(claims.PreferredUsername) {
		http.Error(w, fmt.Sprintf("user %q is not allowed", claims.PreferredUsername), http.StatusForbidden)
		return
	}
	u, err := s.Store.EnsureUser(r.Context(), claims.PreferredUsername)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.startSession(w, r, u)
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		_ = s.Store.DeleteSession(r.Context(), c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func urlQueryEscape(s string) string {
	r := strings.NewReplacer("%", "%25", "&", "%26", "+", "%2B", "#", "%23", " ", "%20", "?", "%3F")
	return r.Replace(s)
}

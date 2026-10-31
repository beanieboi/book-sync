// book-sync is a small ebook server: a shared EPUB library over OPDS, per-user
// reading progress over kosync, and a minimal web interface. See
// architecture-decisions/book-sync for the design.
//
//	book-sync                serve (the default)
//	book-sync import-cwng    build a state directory from a Calibre-Web NextGen export
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"code.abwesend.com/homelab/book-sync/internal/auth"
	"code.abwesend.com/homelab/book-sync/internal/cwng"
	"code.abwesend.com/homelab/book-sync/internal/kosync"
	"code.abwesend.com/homelab/book-sync/internal/library"
	"code.abwesend.com/homelab/book-sync/internal/meta"
	"code.abwesend.com/homelab/book-sync/internal/opds"
	"code.abwesend.com/homelab/book-sync/internal/store"
	"code.abwesend.com/homelab/book-sync/internal/web"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "import-cwng":
			if err := cwng.Main(os.Args[2:]); err != nil {
				log.Fatalf("import-cwng: %v", err)
			}
			return
		case "serve":
		case "-h", "--help", "help":
			fmt.Println("usage: book-sync [serve | import-cwng ...]")
			return
		default:
			log.Fatalf("unknown command %q", os.Args[1])
		}
	}
	if err := serve(); err != nil {
		log.Fatal(err)
	}
}

func serve() error {
	stateDir := env("STATE_DIR", "dev-state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(stateDir, "book-sync.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	lib, err := library.New(stateDir, st)
	if err != nil {
		return err
	}
	lib.Sweep(context.Background())

	allowed := auth.ParseAllowed(os.Getenv("ALLOWED_USERS"))
	devUser := ""
	oidc := &auth.OIDC{Issuer: os.Getenv("OIDC_ISSUER"), ClientID: os.Getenv("OIDC_CLIENT_ID"), ClientSecret: os.Getenv("OIDC_CLIENT_SECRET")}
	if !oidc.Enabled() {
		devUser = os.Getenv("DEV_USER")
		if devUser == "" {
			log.Println("warning: OIDC_ISSUER is not set; the web interface cannot log anyone in (set DEV_USER for local development)")
		} else {
			allowed[devUser] = true // also for OPDS and kosync device passwords
			log.Printf("warning: development mode, every browser request runs as %q", devUser)
		}
	}
	if len(allowed) == 0 {
		log.Println("warning: ALLOWED_USERS is empty; nobody can log in or sync")
	}

	devices := auth.Devices{Store: st, Allowed: allowed}
	srv := &web.Server{
		Store: st, Library: lib, OIDC: oidc, Allowed: allowed, DevUser: devUser,
		Lookup: meta.Lookup{Sources: meta.DefaultSources(os.Getenv("GOOGLE_BOOKS_KEY"))},
	}
	mux := http.NewServeMux()
	mux.Handle("/", srv.Handler())
	(&opds.Handler{Store: st, Devices: devices, Files: srv.FileHandler()}).Mount(mux)
	(&kosync.Handler{Store: st, Devices: devices}).Mount(mux, "/kosync")

	addr := net.JoinHostPort(env("HOST", "127.0.0.1"), env("PORT", "8080"))
	server := &http.Server{
		Addr:              addr,
		Handler:           logging(mux),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	log.Printf("book-sync listening on %s, state in %s", addr, stateDir)

	errc := make(chan error, 1)
	go func() { errc <- server.Serve(ln) }()

	// Hourly housekeeping.
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for range t.C {
			lib.Sweep(context.Background())
			_ = st.ExpireSessions(context.Background())
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	select {
	case err := <-errc:
		return err
	case s := <-sig:
		log.Printf("%s, shutting down", s)
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(c int) { w.code = c; w.ResponseWriter.WriteHeader(c) }

func logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w, code: 200}
		start := time.Now()
		next.ServeHTTP(sw, r)
		log.Printf("%s %s %d %s", r.Method, r.URL.RequestURI(), sw.code, time.Since(start).Round(time.Millisecond))
	})
}

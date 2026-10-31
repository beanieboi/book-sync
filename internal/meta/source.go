// Package meta looks up book metadata on the internet (ADR 0005). Sources
// share one small interface; Lookup runs them in parallel and ranks the
// candidates.
package meta

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Query is what the sources get. ISBN wins when present.
type Query struct {
	ISBN     string
	Title    string
	Author   string
	Language string // two-letter, decides the ranking
}

// Candidate is one result from one source. Empty fields are unknown.
type Candidate struct {
	Source      string   `json:"source"`
	Title       string   `json:"title,omitempty"`
	Authors     []string `json:"authors,omitempty"`
	Series      string   `json:"series,omitempty"`
	SeriesIndex *float64 `json:"series_index,omitempty"`
	Publisher   string   `json:"publisher,omitempty"`
	PubDate     string   `json:"pubdate,omitempty"`
	Language    string   `json:"language,omitempty"`
	ISBN        string   `json:"isbn,omitempty"`
	Description string   `json:"description,omitempty"`
	CoverURL    string   `json:"cover_url,omitempty"`
	URL         string   `json:"url,omitempty"` // the record on the source's site
}

// Source is one metadata provider.
type Source interface {
	Name() string
	Search(ctx context.Context, q Query) ([]Candidate, error)
}

// Timeout is the budget for the whole lookup (ADR 0005).
const Timeout = 10 * time.Second

// Result is the outcome of a lookup: ranked candidates plus the sources that
// failed, by name, with the reason.
type Result struct {
	Candidates []Candidate       `json:"candidates"`
	Errors     map[string]string `json:"errors,omitempty"`
}

type Lookup struct {
	Sources []Source
}

var client = &http.Client{Timeout: Timeout}

// DefaultSources is Open Library, DNB and, with a key, Google Books.
func DefaultSources(googleKey string) []Source {
	s := []Source{OpenLibrary{}, DNB{}}
	if googleKey != "" {
		s = append(s, GoogleBooks{Key: googleKey})
	}
	return s
}

// Run queries every source within Timeout and returns candidates ordered by
// source rank, then by the source's own order.
func (l Lookup) Run(ctx context.Context, q Query) Result {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	type res struct {
		name string
		c    []Candidate
		err  error
	}
	out := make(chan res, len(l.Sources))
	var wg sync.WaitGroup
	for _, s := range l.Sources {
		wg.Add(1)
		go func(s Source) {
			defer wg.Done()
			c, err := s.Search(ctx, q)
			out <- res{s.Name(), c, err}
		}(s)
	}
	wg.Wait()
	close(out)
	r := Result{Errors: map[string]string{}}
	bySource := map[string][]Candidate{}
	for x := range out {
		if x.err != nil {
			r.Errors[x.name] = x.err.Error()
			continue
		}
		bySource[x.name] = x.c
	}
	order := rank(q.Language)
	for _, name := range order {
		r.Candidates = append(r.Candidates, bySource[name]...)
	}
	// Sources not in the rank list, in name order.
	var rest []string
	for name := range bySource {
		if !contains(order, name) {
			rest = append(rest, name)
		}
	}
	sort.Strings(rest)
	for _, name := range rest {
		r.Candidates = append(r.Candidates, bySource[name]...)
	}
	if len(r.Errors) == 0 {
		r.Errors = nil
	}
	return r
}

func rank(lang string) []string {
	if strings.EqualFold(lang, "de") {
		return []string{"DNB", "Open Library", "Google Books"}
	}
	return []string{"Open Library", "Google Books", "DNB"}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// Merge fills empty fields of base from the candidate: the prefill of the
// review form. Non-empty fields of base win (ADR 0005).
func Merge(base Candidate, c Candidate) Candidate {
	if base.Title == "" {
		base.Title = c.Title
	}
	if len(base.Authors) == 0 {
		base.Authors = c.Authors
	}
	if base.Series == "" {
		base.Series, base.SeriesIndex = c.Series, c.SeriesIndex
	}
	if base.Publisher == "" {
		base.Publisher = c.Publisher
	}
	if base.PubDate == "" {
		base.PubDate = c.PubDate
	}
	if base.Language == "" {
		base.Language = c.Language
	}
	if base.ISBN == "" {
		base.ISBN = c.ISBN
	}
	if base.Description == "" {
		base.Description = c.Description
	}
	if base.CoverURL == "" {
		base.CoverURL = c.CoverURL
	}
	return base
}

// FetchCover downloads a candidate's cover, at most 10 MB.
func FetchCover(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &httpError{resp.StatusCode}
	}
	return readAll(resp.Body, 10<<20)
}

const userAgent = "book-sync/1.0 (+https://code.abwesend.com/homelab/book-sync)"

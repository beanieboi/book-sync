package meta

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

type httpError struct{ code int }

func (e *httpError) Error() string { return fmt.Sprintf("HTTP %d", e.code) }

func getJSON(ctx context.Context, url string, v any) error {
	body, err := get(ctx, url, "application/json")
	if err != nil {
		return err
	}
	return json.Unmarshal(body, v)
}

func get(ctx context.Context, url, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", accept)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &httpError{resp.StatusCode}
	}
	return readAll(resp.Body, 4<<20)
}

func readAll(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("response larger than %d bytes", limit)
	}
	return b, nil
}

var reTags = regexp.MustCompile(`<[^>]*>`)

// stripTags removes HTML from descriptions; Google Books returns markup.
func stripTags(s string) string {
	s = strings.ReplaceAll(s, "<br>", "\n")
	s = strings.ReplaceAll(s, "<br/>", "\n")
	s = strings.ReplaceAll(s, "<p>", "\n")
	return strings.TrimSpace(reTags.ReplaceAllString(s, ""))
}

var nonISBN = regexp.MustCompile(`[^0-9Xx]`)

func cleanISBN(s string) string {
	s = nonISBN.ReplaceAllString(s, "")
	if len(s) == 10 || len(s) == 13 {
		return strings.ToUpper(s)
	}
	return ""
}

// pickISBN prefers an ISBN-13.
func pickISBN(isbns []string) string {
	best := ""
	for _, s := range isbns {
		c := cleanISBN(s)
		if c == "" {
			continue
		}
		if len(c) == 13 {
			return c
		}
		if best == "" {
			best = c
		}
	}
	return best
}

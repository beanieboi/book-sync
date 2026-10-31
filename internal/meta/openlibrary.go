package meta

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// OpenLibrary uses the search API, then the work record for a description.
type OpenLibrary struct{}

func (OpenLibrary) Name() string { return "Open Library" }

type olSearch struct {
	Docs []struct {
		Key              string   `json:"key"`
		Title            string   `json:"title"`
		AuthorName       []string `json:"author_name"`
		ISBN             []string `json:"isbn"`
		CoverI           int      `json:"cover_i"`
		FirstPublishYear int      `json:"first_publish_year"`
		Publisher        []string `json:"publisher"`
		Language         []string `json:"language"`
	} `json:"docs"`
}

type olWork struct {
	Description any `json:"description"` // string or {"value": string}
}

func (OpenLibrary) Search(ctx context.Context, q Query) ([]Candidate, error) {
	v := url.Values{}
	if q.ISBN != "" {
		v.Set("q", "isbn:"+q.ISBN)
	} else {
		v.Set("title", q.Title)
		if q.Author != "" {
			v.Set("author", q.Author)
		}
	}
	v.Set("limit", "5")
	v.Set("fields", "key,title,author_name,isbn,cover_i,first_publish_year,publisher,language")
	var res olSearch
	if err := getJSON(ctx, "https://openlibrary.org/search.json?"+v.Encode(), &res); err != nil {
		return nil, err
	}
	var out []Candidate
	for i, d := range res.Docs {
		c := Candidate{
			Source:  "Open Library",
			Title:   d.Title,
			Authors: d.AuthorName,
			ISBN:    pickISBN(d.ISBN),
			URL:     "https://openlibrary.org" + d.Key,
		}
		if q.ISBN != "" {
			c.ISBN = q.ISBN
		}
		if len(d.Publisher) > 0 {
			c.Publisher = d.Publisher[0]
		}
		if d.FirstPublishYear > 0 {
			c.PubDate = fmt.Sprint(d.FirstPublishYear)
		}
		if len(d.Language) > 0 {
			c.Language = lang3to2(d.Language[0])
		}
		if d.CoverI > 0 {
			c.CoverURL = fmt.Sprintf("https://covers.openlibrary.org/b/id/%d-L.jpg", d.CoverI)
		}
		// One extra round trip for the description, top three only.
		if i < 3 && strings.HasPrefix(d.Key, "/works/") {
			var w olWork
			if err := getJSON(ctx, "https://openlibrary.org"+d.Key+".json", &w); err == nil {
				switch desc := w.Description.(type) {
				case string:
					c.Description = strings.TrimSpace(desc)
				case map[string]any:
					if s, ok := desc["value"].(string); ok {
						c.Description = strings.TrimSpace(s)
					}
				}
			}
		}
		out = append(out, c)
	}
	return out, nil
}

var lang3 = map[string]string{"eng": "en", "ger": "de", "deu": "de", "spa": "es", "fre": "fr", "fra": "fr", "ita": "it", "dut": "nl", "nld": "nl", "por": "pt", "rus": "ru", "jpn": "ja", "chi": "zh", "zho": "zh", "swe": "sv", "dan": "da", "nor": "no", "fin": "fi", "pol": "pl", "cze": "cs", "ces": "cs"}

func lang3to2(s string) string {
	s = strings.ToLower(s)
	if two, ok := lang3[s]; ok {
		return two
	}
	if len(s) == 2 {
		return s
	}
	return ""
}

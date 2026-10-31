package meta

import (
	"context"
	"net/url"
	"strings"
)

// GoogleBooks is enabled only with an API key (ADR 0005).
type GoogleBooks struct{ Key string }

func (GoogleBooks) Name() string { return "Google Books" }

type gbVolumes struct {
	Items []struct {
		VolumeInfo struct {
			Title               string   `json:"title"`
			Subtitle            string   `json:"subtitle"`
			Authors             []string `json:"authors"`
			Publisher           string   `json:"publisher"`
			PublishedDate       string   `json:"publishedDate"`
			Description         string   `json:"description"`
			Language            string   `json:"language"`
			InfoLink            string   `json:"infoLink"`
			IndustryIdentifiers []struct {
				Type       string `json:"type"`
				Identifier string `json:"identifier"`
			} `json:"industryIdentifiers"`
			ImageLinks struct {
				Thumbnail string `json:"thumbnail"`
			} `json:"imageLinks"`
		} `json:"volumeInfo"`
	} `json:"items"`
}

func (g GoogleBooks) Search(ctx context.Context, q Query) ([]Candidate, error) {
	var query string
	if q.ISBN != "" {
		query = "isbn:" + q.ISBN
	} else {
		query = "intitle:" + quote(q.Title)
		if q.Author != "" {
			query += " inauthor:" + quote(q.Author)
		}
	}
	v := url.Values{"q": {query}, "maxResults": {"5"}, "key": {g.Key}}
	var res gbVolumes
	if err := getJSON(ctx, "https://www.googleapis.com/books/v1/volumes?"+v.Encode(), &res); err != nil {
		return nil, err
	}
	var out []Candidate
	for _, it := range res.Items {
		vi := it.VolumeInfo
		c := Candidate{
			Source:      "Google Books",
			Title:       vi.Title,
			Authors:     vi.Authors,
			Publisher:   vi.Publisher,
			PubDate:     vi.PublishedDate,
			Description: stripTags(vi.Description),
			Language:    strings.ToLower(vi.Language),
			URL:         vi.InfoLink,
		}
		if vi.Subtitle != "" {
			c.Title += ": " + vi.Subtitle
		}
		var isbns []string
		for _, id := range vi.IndustryIdentifiers {
			if strings.HasPrefix(id.Type, "ISBN") {
				isbns = append(isbns, id.Identifier)
			}
		}
		c.ISBN = pickISBN(isbns)
		if t := vi.ImageLinks.Thumbnail; t != "" {
			t = strings.Replace(t, "http://", "https://", 1)
			t = strings.Replace(t, "zoom=1", "zoom=2", 1)
			c.CoverURL = t
		}
		out = append(out, c)
	}
	return out, nil
}

func quote(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, "") + `"`
}

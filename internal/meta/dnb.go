package meta

import (
	"context"
	"encoding/xml"
	"net/url"
	"regexp"
	"strings"
)

// DNB is the Deutsche Nationalbibliothek's SRU interface, Dublin Core
// records, no key needed. Best for German titles (ADR 0005).
type DNB struct{}

func (DNB) Name() string { return "DNB" }

type dnbResponse struct {
	Records []struct {
		Data struct {
			DC struct {
				Titles      []string `xml:"title"`
				Creators    []string `xml:"creator"`
				Publishers  []string `xml:"publisher"`
				Dates       []string `xml:"date"`
				Identifiers []string `xml:"identifier"`
				Languages   []string `xml:"language"`
				Description []string `xml:"description"`
			} `xml:"dc"`
		} `xml:"recordData"`
	} `xml:"records>record"`
}

var reDNBCreator = regexp.MustCompile(`\s*\[.*?\]\s*$`) // "Name [Verfasser]"

func (DNB) Search(ctx context.Context, q Query) ([]Candidate, error) {
	var cql string
	if q.ISBN != "" {
		cql = "num=" + q.ISBN
	} else {
		cql = `tit="` + strings.ReplaceAll(q.Title, `"`, "") + `"`
		if q.Author != "" {
			// The last word of the author is the surname in almost all cases.
			parts := strings.Fields(q.Author)
			cql += ` and per="` + strings.ReplaceAll(parts[len(parts)-1], `"`, "") + `"`
		}
	}
	// Online resources and books only; the catalogue also holds audio.
	v := url.Values{
		"version":        {"1.1"},
		"operation":      {"searchRetrieve"},
		"query":          {cql},
		"recordSchema":   {"oai_dc"},
		"maximumRecords": {"5"},
	}
	body, err := get(ctx, "https://services.dnb.de/sru/dnb?"+v.Encode(), "application/xml")
	if err != nil {
		return nil, err
	}
	var res dnbResponse
	dec := xml.NewDecoder(strings.NewReader(string(body)))
	dec.Strict = false
	if err := dec.Decode(&res); err != nil {
		return nil, err
	}
	var out []Candidate
	for _, r := range res.Records {
		dc := r.Data.DC
		c := Candidate{Source: "DNB", Language: "de"}
		if len(dc.Titles) > 0 {
			c.Title = cleanDNBTitle(dc.Titles[0])
		}
		for _, cr := range dc.Creators {
			name := strings.TrimSpace(reDNBCreator.ReplaceAllString(cr, ""))
			if i := strings.Index(name, ", "); i > 0 && strings.Count(name, ", ") == 1 {
				name = name[i+2:] + " " + name[:i] // "Nachname, Vorname"
			}
			if name != "" {
				c.Authors = append(c.Authors, name)
			}
		}
		if len(dc.Publishers) > 0 {
			c.Publisher = strings.TrimSpace(dc.Publishers[0])
		}
		if len(dc.Dates) > 0 {
			c.PubDate = strings.TrimSpace(dc.Dates[0])
		}
		if len(dc.Languages) > 0 {
			if l := lang3to2(strings.TrimSpace(dc.Languages[0])); l != "" {
				c.Language = l
			}
		}
		for _, id := range dc.Identifiers {
			if strings.HasPrefix(id, "URN:") || strings.HasPrefix(id, "http") {
				if c.URL == "" && strings.Contains(id, "d-nb.info") {
					c.URL = id
				}
				continue
			}
			if isbn := cleanISBN(id); isbn != "" && c.ISBN == "" {
				c.ISBN = isbn
			}
		}
		if q.ISBN != "" && c.ISBN == "" {
			c.ISBN = q.ISBN
		}
		if len(dc.Description) > 0 {
			c.Description = strings.TrimSpace(dc.Description[0])
		}
		if c.ISBN != "" {
			c.CoverURL = "https://portal.dnb.de/opac/mvb/cover?isbn=" + c.ISBN
		}
		if c.Title == "" {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

// DNB titles come as "Titel / Verfasser ; Übersetzung ..." or with the
// responsibility statement after a slash. Keep the title proper.
func cleanDNBTitle(t string) string {
	if i := strings.Index(t, " / "); i > 0 {
		t = t[:i]
	}
	return strings.TrimSpace(t)
}

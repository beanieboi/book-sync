package meta

import (
	"context"
	"errors"
	"testing"
)

type fake struct {
	name string
	c    []Candidate
	err  error
}

func (f fake) Name() string                                       { return f.name }
func (f fake) Search(context.Context, Query) ([]Candidate, error) { return f.c, f.err }

func TestRunRanksAndReportsErrors(t *testing.T) {
	l := Lookup{Sources: []Source{
		fake{name: "Open Library", c: []Candidate{{Source: "Open Library", Title: "OL"}}},
		fake{name: "DNB", c: []Candidate{{Source: "DNB", Title: "DNB"}}},
		fake{name: "Google Books", err: errors.New("HTTP 429")},
	}}
	r := l.Run(context.Background(), Query{Title: "x", Language: "en"})
	if len(r.Candidates) != 2 || r.Candidates[0].Source != "Open Library" {
		t.Fatalf("en ranking: %+v", r.Candidates)
	}
	if r.Errors["Google Books"] != "HTTP 429" {
		t.Fatalf("errors %v", r.Errors)
	}
	r = l.Run(context.Background(), Query{Title: "x", Language: "de"})
	if r.Candidates[0].Source != "DNB" {
		t.Fatalf("de ranking: %+v", r.Candidates)
	}
}

func TestMerge(t *testing.T) {
	idx := 2.0
	base := Candidate{Title: "Mine", Authors: []string{"Me"}}
	got := Merge(base, Candidate{Title: "Theirs", Publisher: "P", Series: "S", SeriesIndex: &idx, CoverURL: "u"})
	if got.Title != "Mine" || got.Publisher != "P" || got.Series != "S" || *got.SeriesIndex != 2 || got.CoverURL != "u" || got.Authors[0] != "Me" {
		t.Fatalf("%+v", got)
	}
}

func TestHelpers(t *testing.T) {
	if pickISBN([]string{"0441172719", "978-0-441-17271-9"}) != "9780441172719" {
		t.Error("ISBN-13 should win")
	}
	if pickISBN([]string{"junk"}) != "" {
		t.Error("junk accepted")
	}
	if stripTags("<p>Hello <b>World</b></p><br>x") != "Hello World\nx" {
		t.Errorf("%q", stripTags("<p>Hello <b>World</b></p><br>x"))
	}
	if cleanDNBTitle("Der Schwarm : Roman / Frank Schätzing") != "Der Schwarm : Roman" {
		t.Error(cleanDNBTitle("Der Schwarm : Roman / Frank Schätzing"))
	}
}

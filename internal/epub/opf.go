package epub

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// Metadata is what book-sync reads from and writes to an OPF.
type Metadata struct {
	Title       string            `json:"title"`
	Authors     []string          `json:"authors"`
	Series      string            `json:"series,omitempty"`
	SeriesIndex *float64          `json:"series_index,omitempty"`
	Publisher   string            `json:"publisher,omitempty"`
	PubDate     string            `json:"pubdate,omitempty"`
	Language    string            `json:"language,omitempty"`
	ISBN        string            `json:"isbn,omitempty"`
	Description string            `json:"description,omitempty"`
	Identifiers map[string]string `json:"identifiers,omitempty"`
}

// Info is the result of reading an EPUB.
type Info struct {
	Metadata  Metadata
	OPFPath   string // zip name of the package document
	CoverPath string // zip name of the cover image, or ""
	CoverType string // media type of the cover, or ""
}

type container struct {
	Rootfiles []struct {
		FullPath string `xml:"full-path,attr"`
	} `xml:"rootfiles>rootfile"`
}

type opfPackage struct {
	Metadata struct {
		Titles      []string  `xml:"title"`
		Creators    []creator `xml:"creator"`
		Languages   []string  `xml:"language"`
		Publishers  []string  `xml:"publisher"`
		Dates       []string  `xml:"date"`
		Description []string  `xml:"description"`
		Identifiers []struct {
			ID     string `xml:"id,attr"`
			Scheme string `xml:"scheme,attr"`
			Value  string `xml:",chardata"`
		} `xml:"identifier"`
		Metas []struct {
			Name     string `xml:"name,attr"`
			Content  string `xml:"content,attr"`
			Property string `xml:"property,attr"`
			Refines  string `xml:"refines,attr"`
			ID       string `xml:"id,attr"`
			Value    string `xml:",chardata"`
		} `xml:"meta"`
	} `xml:"metadata"`
	Manifest struct {
		Items []struct {
			ID         string `xml:"id,attr"`
			Href       string `xml:"href,attr"`
			MediaType  string `xml:"media-type,attr"`
			Properties string `xml:"properties,attr"`
		} `xml:"item"`
	} `xml:"manifest"`
}

type creator struct {
	Role  string `xml:"role,attr"`
	Value string `xml:",chardata"`
}

// Read opens the EPUB and extracts metadata and the cover's location.
func Read(zipPath string) (*Info, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, fmt.Errorf("not a zip: %w", err)
	}
	defer zr.Close()
	return read(&zr.Reader)
}

func read(zr *zip.Reader) (*Info, error) {
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}
	cf := files["META-INF/container.xml"]
	if cf == nil {
		return nil, errors.New("no META-INF/container.xml")
	}
	var c container
	if err := decodeZip(cf, &c); err != nil {
		return nil, fmt.Errorf("container.xml: %w", err)
	}
	if len(c.Rootfiles) == 0 || c.Rootfiles[0].FullPath == "" {
		return nil, errors.New("container.xml names no rootfile")
	}
	opfName := c.Rootfiles[0].FullPath
	of := files[opfName]
	if of == nil {
		return nil, fmt.Errorf("rootfile %q missing", opfName)
	}
	var p opfPackage
	if err := decodeZip(of, &p); err != nil {
		return nil, fmt.Errorf("opf: %w", err)
	}
	info := &Info{OPFPath: opfName}
	m := &info.Metadata
	m.Identifiers = map[string]string{}
	if len(p.Metadata.Titles) > 0 {
		m.Title = strings.TrimSpace(p.Metadata.Titles[0])
	}
	for _, cr := range p.Metadata.Creators {
		if cr.Role != "" && cr.Role != "aut" {
			continue
		}
		if v := strings.TrimSpace(cr.Value); v != "" {
			m.Authors = append(m.Authors, v)
		}
	}
	if len(p.Metadata.Languages) > 0 {
		m.Language = normLang(p.Metadata.Languages[0])
	}
	if len(p.Metadata.Publishers) > 0 {
		m.Publisher = strings.TrimSpace(p.Metadata.Publishers[0])
	}
	for _, d := range p.Metadata.Dates {
		if d = strings.TrimSpace(d); len(d) >= 4 {
			m.PubDate = d
			if len(d) > 10 {
				m.PubDate = d[:10]
			}
			break
		}
	}
	if len(p.Metadata.Description) > 0 {
		m.Description = strings.TrimSpace(p.Metadata.Description[0])
	}
	for _, id := range p.Metadata.Identifiers {
		v := strings.TrimSpace(id.Value)
		scheme := strings.ToLower(id.Scheme)
		switch {
		case strings.HasPrefix(strings.ToLower(v), "urn:isbn:"):
			scheme, v = "isbn", v[9:]
		case strings.HasPrefix(strings.ToLower(v), "urn:uuid:"):
			scheme, v = "uuid", v[9:]
		case scheme == "" && strings.Contains(v, ":"):
			parts := strings.SplitN(v, ":", 2)
			scheme, v = strings.ToLower(parts[0]), parts[1]
		}
		if scheme == "" || v == "" {
			continue
		}
		if scheme == "isbn" {
			if isbn := cleanISBN(v); isbn != "" {
				m.ISBN = isbn
			}
			continue
		}
		if scheme != "uuid" && scheme != "calibre" {
			m.Identifiers[scheme] = v
		}
	}
	coverID := ""
	for _, meta := range p.Metadata.Metas {
		switch {
		case meta.Name == "cover":
			coverID = meta.Content
		case meta.Name == "calibre:series":
			m.Series = meta.Content
		case meta.Name == "calibre:series_index":
			if f, err := strconv.ParseFloat(meta.Content, 64); err == nil {
				m.SeriesIndex = &f
			}
		case meta.Property == "belongs-to-collection" && m.Series == "":
			m.Series = strings.TrimSpace(meta.Value)
		case meta.Property == "group-position" && m.SeriesIndex == nil:
			if f, err := strconv.ParseFloat(strings.TrimSpace(meta.Value), 64); err == nil {
				m.SeriesIndex = &f
			}
		}
	}
	opfDir := path.Dir(opfName)
	for _, it := range p.Manifest.Items {
		isCover := strings.Contains(" "+it.Properties+" ", " cover-image ") || (coverID != "" && it.ID == coverID)
		if !isCover || !strings.HasPrefix(it.MediaType, "image/") {
			continue
		}
		name := resolve(opfDir, it.Href)
		if files[name] != nil {
			info.CoverPath, info.CoverType = name, it.MediaType
			break
		}
	}
	return info, nil
}

func decodeZip(f *zip.File, v any) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	dec := xml.NewDecoder(io.LimitReader(rc, 8<<20))
	dec.Strict = false
	return dec.Decode(v)
}

func resolve(dir, href string) string {
	if i := strings.IndexAny(href, "?#"); i >= 0 {
		href = href[:i]
	}
	href = strings.ReplaceAll(href, "%20", " ")
	if dir == "." || dir == "" {
		return path.Clean(href)
	}
	return path.Clean(path.Join(dir, href))
}

// ReadEntry returns the contents of one zip entry.
func ReadEntry(zipPath, name string) ([]byte, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == name {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			return io.ReadAll(io.LimitReader(rc, 32<<20))
		}
	}
	return nil, errors.New("entry not found")
}

var nonISBN = regexp.MustCompile(`[^0-9Xx]`)

func cleanISBN(s string) string {
	s = nonISBN.ReplaceAllString(s, "")
	if len(s) == 10 || len(s) == 13 {
		return strings.ToUpper(s)
	}
	return ""
}

// CleanISBN strips separators and validates length.
func CleanISBN(s string) string { return cleanISBN(s) }

var lang3 = map[string]string{"eng": "en", "deu": "de", "ger": "de", "spa": "es", "fra": "fr", "fre": "fr", "ita": "it", "nld": "nl", "dut": "nl", "por": "pt", "rus": "ru", "jpn": "ja", "zho": "zh", "chi": "zh", "swe": "sv", "dan": "da", "nor": "no", "fin": "fi", "pol": "pl", "ces": "cs", "cze": "cs"}

// normLang reduces a language tag to its two-letter code where it knows one.
func normLang(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if i := strings.IndexAny(s, "-_"); i > 0 {
		s = s[:i]
	}
	if two, ok := lang3[s]; ok {
		return two
	}
	return s
}

// NormLang is normLang for other packages.
func NormLang(s string) string { return normLang(s) }

package epub

import (
	"archive/zip"
	"fmt"
	"html"
	"io"
	"os"
	"path"
	"regexp"
	"strings"
)

// Rewrite copies src to dst with the metadata in the OPF replaced and, when
// cover is not nil, a new cover image added and declared (ADR 0004). All
// other entries are copied raw, compressed or stored as they were.
//
// The OPF is edited as text: the dc elements and calibre metas that we set
// are removed from <metadata> and ours are inserted before </metadata>.
// encoding/xml would not preserve namespace prefixes, so it is not used for
// writing.
func Rewrite(src, dst string, m Metadata, cover []byte) error {
	info, err := Read(src)
	if err != nil {
		return err
	}
	zr, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer zr.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	zw := zip.NewWriter(out)

	// mimetype first, stored.
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "mimetype", Method: zip.Store})
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte("application/epub+zip")); err != nil {
		return err
	}

	coverName := ""
	if cover != nil {
		coverName = path.Join(path.Dir(info.OPFPath), "book-sync-cover.jpg")
		if path.Dir(info.OPFPath) == "." {
			coverName = "book-sync-cover.jpg"
		}
	}

	for _, f := range zr.File {
		if f.Name == "mimetype" || f.Name == coverName {
			continue
		}
		hdr := &zip.FileHeader{Name: f.Name, Method: f.Method, Modified: f.Modified}
		if f.FileInfo().IsDir() {
			continue
		}
		if f.Name == info.OPFPath {
			rc, err := f.Open()
			if err != nil {
				return err
			}
			opf, err := io.ReadAll(io.LimitReader(rc, 8<<20))
			rc.Close()
			if err != nil {
				return err
			}
			opf = editOPF(opf, m, info, coverName)
			hdr.Method = zip.Deflate
			w, err := zw.CreateHeader(hdr)
			if err != nil {
				return err
			}
			if _, err := w.Write(opf); err != nil {
				return err
			}
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			rc.Close()
			return err
		}
		_, err = io.Copy(w, rc)
		rc.Close()
		if err != nil {
			return err
		}
	}
	if cover != nil {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: coverName, Method: zip.Store})
		if err != nil {
			return err
		}
		if _, err := w.Write(cover); err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return out.Close()
}

var (
	reMetadataOpen  = regexp.MustCompile(`(?s)<(?:[A-Za-z0-9_]+:)?metadata\b[^>]*>`)
	reMetadataClose = regexp.MustCompile(`</(?:[A-Za-z0-9_]+:)?metadata\s*>`)
	reManifestClose = regexp.MustCompile(`</(?:[A-Za-z0-9_]+:)?manifest\s*>`)
	reDCPrefix      = regexp.MustCompile(`xmlns:([A-Za-z0-9_]+)="http://purl\.org/dc/elements/1\.1/"`)
	reMetaTag       = regexp.MustCompile(`(?s)<(?:[A-Za-z0-9_]+:)?meta\b[^>]*?(?:/>|>.*?</(?:[A-Za-z0-9_]+:)?meta\s*>)`)
	reItemTag       = regexp.MustCompile(`(?s)<(?:[A-Za-z0-9_]+:)?item\b[^>]*?/?>`)
	reAttr          = regexp.MustCompile(`([A-Za-z0-9_:-]+)\s*=\s*"([^"]*)"`)
	reBlankLines    = regexp.MustCompile(`\n[ \t]*(?:\r?\n[ \t]*)+`)
)

func editOPF(opf []byte, m Metadata, info *Info, coverName string) []byte {
	s := string(opf)
	open := reMetadataOpen.FindStringIndex(s)
	closeIdx := reMetadataClose.FindStringIndex(s)
	if open == nil || closeIdx == nil || closeIdx[0] < open[1] {
		return opf // leave an OPF we do not understand untouched
	}
	head, meta, tail := s[:open[1]], s[open[1]:closeIdx[0]], s[closeIdx[0]:]

	dc := "dc"
	declare := ""
	if mm := reDCPrefix.FindStringSubmatch(s); mm != nil {
		dc = mm[1]
	} else {
		declare = ` xmlns:dc="http://purl.org/dc/elements/1.1/"`
	}

	// Remove what we are about to set.
	for _, el := range []string{"title", "creator", "language", "publisher", "date", "description"} {
		meta = removeElement(meta, dc+":"+el)
	}
	meta = removeISBN(meta, dc)
	meta = reMetaTag.ReplaceAllStringFunc(meta, func(tag string) string {
		a := attrs(tag)
		switch a["name"] {
		case "calibre:series", "calibre:series_index":
			return ""
		case "cover":
			if coverName != "" {
				return ""
			}
		}
		switch a["property"] {
		case "belongs-to-collection", "group-position", "collection-type":
			return ""
		}
		return tag
	})

	var b strings.Builder
	esc := func(v string) string { return html.EscapeString(v) }
	b.WriteString("\n")
	fmt.Fprintf(&b, "<%s:title%s>%s</%s:title>\n", dc, declare, esc(m.Title), dc)
	for _, a := range m.Authors {
		fmt.Fprintf(&b, "<%s:creator%s>%s</%s:creator>\n", dc, declare, esc(a), dc)
	}
	if m.Language != "" {
		fmt.Fprintf(&b, "<%s:language%s>%s</%s:language>\n", dc, declare, esc(m.Language), dc)
	}
	if m.Publisher != "" {
		fmt.Fprintf(&b, "<%s:publisher%s>%s</%s:publisher>\n", dc, declare, esc(m.Publisher), dc)
	}
	if m.PubDate != "" {
		fmt.Fprintf(&b, "<%s:date%s>%s</%s:date>\n", dc, declare, esc(m.PubDate), dc)
	}
	if m.Description != "" {
		fmt.Fprintf(&b, "<%s:description%s>%s</%s:description>\n", dc, declare, esc(m.Description), dc)
	}
	if m.ISBN != "" {
		fmt.Fprintf(&b, "<%s:identifier%s opf:scheme=\"ISBN\">urn:isbn:%s</%s:identifier>\n", dc, declare, esc(m.ISBN), dc)
		if !strings.Contains(head, `xmlns:opf=`) {
			// opf prefix undeclared: fall back to the EPUB 2 form without it.
			b2 := strings.Replace(b.String(), ` opf:scheme="ISBN"`, ``, 1)
			b.Reset()
			b.WriteString(b2)
		}
	}
	if m.Series != "" {
		fmt.Fprintf(&b, "<meta name=\"calibre:series\" content=\"%s\"/>\n", esc(m.Series))
		if m.SeriesIndex != nil {
			fmt.Fprintf(&b, "<meta name=\"calibre:series_index\" content=\"%g\"/>\n", *m.SeriesIndex)
		}
	}
	if coverName != "" {
		b.WriteString("<meta name=\"cover\" content=\"book-sync-cover\"/>\n")
	}
	meta = reBlankLines.ReplaceAllString(meta, "\n")
	meta = strings.TrimRight(meta, " \t\r\n") + b.String()
	s = head + meta + tail

	if coverName != "" {
		// Drop cover-image from other items, add ours.
		s = reItemTag.ReplaceAllStringFunc(s, func(tag string) string {
			a := attrs(tag)
			if !strings.Contains(" "+a["properties"]+" ", " cover-image ") {
				return tag
			}
			props := strings.Fields(strings.ReplaceAll(a["properties"], "cover-image", ""))
			if len(props) == 0 {
				return reAttr.ReplaceAllStringFunc(tag, func(kv string) string {
					if strings.HasPrefix(kv, "properties") {
						return ""
					}
					return kv
				})
			}
			return strings.Replace(tag, `properties="`+a["properties"]+`"`, `properties="`+strings.Join(props, " ")+`"`, 1)
		})
		href := path.Base(coverName)
		item := fmt.Sprintf("<item id=\"book-sync-cover\" href=\"%s\" media-type=\"image/jpeg\" properties=\"cover-image\"/>\n", href)
		if mc := reManifestClose.FindStringIndex(s); mc != nil {
			s = s[:mc[0]] + item + s[mc[0]:]
		}
	}
	return []byte(s)
}

// removeElement deletes every <name ...>...</name> and <name .../> from s.
// dc elements do not nest, so a non-greedy match is enough.
func removeElement(s, name string) string {
	re := regexp.MustCompile(`(?s)<` + regexp.QuoteMeta(name) + `\b[^>]*?(?:/>|>.*?</` + regexp.QuoteMeta(name) + `\s*>)`)
	return re.ReplaceAllString(s, "")
}

func removeISBN(s, dc string) string {
	re := regexp.MustCompile(`(?s)<` + regexp.QuoteMeta(dc) + `:identifier\b[^>]*?(?:/>|>.*?</` + regexp.QuoteMeta(dc) + `:identifier\s*>)`)
	return re.ReplaceAllStringFunc(s, func(tag string) string {
		l := strings.ToLower(tag)
		if strings.Contains(l, "isbn") {
			return ""
		}
		return tag
	})
}

func attrs(tag string) map[string]string {
	out := map[string]string{}
	for _, m := range reAttr.FindAllStringSubmatch(tag, -1) {
		out[m[1]] = m[2]
	}
	return out
}

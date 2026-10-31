package epub

import (
	"archive/zip"
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testOPF = `<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="2.0" unique-identifier="uid">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf">
    <dc:title>Der Schwarm</dc:title>
    <dc:creator opf:role="aut">Frank Schätzing</dc:creator>
    <dc:creator opf:role="trl">Someone Else</dc:creator>
    <dc:language>de</dc:language>
    <dc:identifier id="uid" opf:scheme="uuid">urn:uuid:12345678-1234-1234-1234-123456789abc</dc:identifier>
    <dc:identifier opf:scheme="ISBN">urn:isbn:978-3-462-03374-8</dc:identifier>
    <dc:identifier opf:scheme="AMAZON">B000ABC</dc:identifier>
    <dc:publisher>Kiepenheuer &amp; Witsch</dc:publisher>
    <dc:date>2004-02-20T00:00:00+00:00</dc:date>
    <meta name="cover" content="cover-img"/>
    <meta name="calibre:series" content="Testreihe"/>
    <meta name="calibre:series_index" content="2"/>
  </metadata>
  <manifest>
    <item id="cover-img" href="images/cover.png" media-type="image/png"/>
    <item id="ch1" href="ch1.xhtml" media-type="application/xhtml+xml"/>
  </manifest>
  <spine><itemref idref="ch1"/></spine>
</package>`

// writeTestEpub builds a small valid EPUB and returns its path.
func writeTestEpub(t *testing.T, opf string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.epub")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, _ := zw.CreateHeader(&zip.FileHeader{Name: "mimetype", Method: zip.Store})
	w.Write([]byte("application/epub+zip"))
	add := func(name, content string) {
		w, _ := zw.Create(name)
		w.Write([]byte(content))
	}
	add("META-INF/container.xml", `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`)
	add("OEBPS/content.opf", opf)
	add("OEBPS/ch1.xhtml", `<html xmlns="http://www.w3.org/1999/xhtml"><body><p>`+strings.Repeat("Lorem ipsum dolor sit amet. ", 3000)+`</p></body></html>`)
	add("OEBPS/images/cover.png", "\x89PNG not really")
	zw.Close()
	f.Close()
	return path
}

func TestPartialMD5MatchesReference(t *testing.T) {
	// 5000 bytes: samples at 0, 1024 and 4096 (1024, 1024 and 904 bytes).
	data := make([]byte, 5000)
	for i := range data {
		data[i] = byte(i * 7)
	}
	h := md5.New()
	h.Write(data[0:1024])
	h.Write(data[1024:2048])
	h.Write(data[4096:5000])
	want := hex.EncodeToString(h.Sum(nil))
	got, err := partialMD5(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestPartialMD5Small(t *testing.T) {
	// Shorter than 1024: one sample of the whole file.
	data := []byte("hello")
	sum := md5.Sum(data)
	got, _ := partialMD5(bytes.NewReader(data))
	if got != hex.EncodeToString(sum[:]) {
		t.Fatalf("got %s", got)
	}
}

func TestRead(t *testing.T) {
	path := writeTestEpub(t, testOPF)
	info, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	m := info.Metadata
	if m.Title != "Der Schwarm" {
		t.Errorf("title %q", m.Title)
	}
	if len(m.Authors) != 1 || m.Authors[0] != "Frank Schätzing" {
		t.Errorf("authors %v (translator must be skipped)", m.Authors)
	}
	if m.Language != "de" || m.Publisher != "Kiepenheuer & Witsch" || m.PubDate != "2004-02-20" {
		t.Errorf("lang %q publisher %q date %q", m.Language, m.Publisher, m.PubDate)
	}
	if m.ISBN != "9783462033748" {
		t.Errorf("isbn %q", m.ISBN)
	}
	if m.Identifiers["amazon"] != "B000ABC" || m.Identifiers["uuid"] != "" {
		t.Errorf("identifiers %v", m.Identifiers)
	}
	if m.Series != "Testreihe" || m.SeriesIndex == nil || *m.SeriesIndex != 2 {
		t.Errorf("series %q %v", m.Series, m.SeriesIndex)
	}
	if info.CoverPath != "OEBPS/images/cover.png" || info.CoverType != "image/png" {
		t.Errorf("cover %q %q", info.CoverPath, info.CoverType)
	}
	if info.OPFPath != "OEBPS/content.opf" {
		t.Errorf("opf %q", info.OPFPath)
	}
}

func TestRewrite(t *testing.T) {
	src := writeTestEpub(t, testOPF)
	dst := filepath.Join(t.TempDir(), "out.epub")
	idx := 3.0
	m := Metadata{
		Title: "Neuer Titel", Authors: []string{"A One", "B Two"}, Language: "de",
		Publisher: "Verlag & Co", PubDate: "2005", ISBN: "9781234567897", Description: "Kurz <b>fett</b>",
		Series: "Reihe", SeriesIndex: &idx,
	}
	cover := []byte("\xff\xd8\xff fake jpeg")
	if err := Rewrite(src, dst, m, cover); err != nil {
		t.Fatal(err)
	}
	info, err := Read(dst)
	if err != nil {
		t.Fatal(err)
	}
	got := info.Metadata
	if got.Title != "Neuer Titel" || len(got.Authors) != 2 || got.Authors[1] != "B Two" {
		t.Errorf("title/authors %q %v", got.Title, got.Authors)
	}
	if got.Publisher != "Verlag & Co" || got.PubDate != "2005" || got.ISBN != "9781234567897" || got.Description != "Kurz <b>fett</b>" {
		t.Errorf("publisher %q date %q isbn %q desc %q", got.Publisher, got.PubDate, got.ISBN, got.Description)
	}
	if got.Series != "Reihe" || got.SeriesIndex == nil || *got.SeriesIndex != 3 {
		t.Errorf("series %q %v", got.Series, got.SeriesIndex)
	}
	if got.Identifiers["amazon"] != "B000ABC" {
		t.Errorf("other identifiers must survive: %v", got.Identifiers)
	}
	if info.CoverPath != "OEBPS/book-sync-cover.jpg" || info.CoverType != "image/jpeg" {
		t.Errorf("cover %q %q", info.CoverPath, info.CoverType)
	}
	data, err := ReadEntry(dst, "OEBPS/book-sync-cover.jpg")
	if err != nil || !bytes.Equal(data, cover) {
		t.Errorf("cover bytes: %v", err)
	}
	// mimetype first and stored.
	zr, _ := zip.OpenReader(dst)
	defer zr.Close()
	if zr.File[0].Name != "mimetype" || zr.File[0].Method != zip.Store {
		t.Errorf("first entry %q method %d", zr.File[0].Name, zr.File[0].Method)
	}
	// Exactly one dc:title, the UUID identifier kept.
	opf, _ := ReadEntry(dst, "OEBPS/content.opf")
	if n := strings.Count(string(opf), "<dc:title"); n != 1 {
		t.Errorf("%d dc:title elements", n)
	}
	if !strings.Contains(string(opf), "urn:uuid:12345678") {
		t.Error("uuid identifier lost")
	}
	if strings.Contains(string(opf), "978-3-462-03374-8") {
		t.Error("old ISBN still present")
	}
	// The hash changes with the content, which is the whole point of
	// rewriting before storing (ADR 0004).
	h1, _ := PartialMD5(src)
	h2, _ := PartialMD5(dst)
	if h1 == h2 {
		t.Error("hash unchanged after rewrite")
	}
}

func TestRewriteNoCoverKeepsOld(t *testing.T) {
	src := writeTestEpub(t, testOPF)
	dst := filepath.Join(t.TempDir(), "out.epub")
	if err := Rewrite(src, dst, Metadata{Title: "T", Authors: []string{"A"}}, nil); err != nil {
		t.Fatal(err)
	}
	info, _ := Read(dst)
	if info.CoverPath != "OEBPS/images/cover.png" {
		t.Errorf("cover %q", info.CoverPath)
	}
	if info.Metadata.Title != "T" || info.Metadata.Publisher != "" {
		t.Errorf("metadata %+v", info.Metadata)
	}
}

func TestEPUB3Collection(t *testing.T) {
	opf := strings.Replace(testOPF, `<meta name="calibre:series" content="Testreihe"/>
    <meta name="calibre:series_index" content="2"/>`, `<meta property="belongs-to-collection" id="c1">Drei</meta>
    <meta refines="#c1" property="group-position">7</meta>`, 1)
	info, err := Read(writeTestEpub(t, opf))
	if err != nil {
		t.Fatal(err)
	}
	if info.Metadata.Series != "Drei" || info.Metadata.SeriesIndex == nil || *info.Metadata.SeriesIndex != 7 {
		t.Errorf("series %q %v", info.Metadata.Series, info.Metadata.SeriesIndex)
	}
}

func TestNormLang(t *testing.T) {
	for in, want := range map[string]string{"eng": "en", "en-US": "en", "deu": "de", "DE": "de", "xx": "xx"} {
		if got := normLang(in); got != want {
			t.Errorf("%s: got %s want %s", in, got, want)
		}
	}
}

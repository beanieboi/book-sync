package kosync

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"code.abwesend.com/homelab/book-sync/internal/auth"
	"code.abwesend.com/homelab/book-sync/internal/store"
)

var (
	docA = strings.Repeat("a", 32) // the book's file
	docB = strings.Repeat("b", 32) // an older copy, an alias of the same book
	docU = strings.Repeat("c", 32) // sideloaded, no book
)

type client struct {
	t   *testing.T
	mux *http.ServeMux
	st  *store.Store
	key string
}

func newClient(t *testing.T) *client {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	u, _ := st.EnsureUser(ctx, "ben")
	pw := auth.NewDevicePassword()
	pd, md := auth.Digests(pw)
	st.AddDevice(ctx, u.ID, "t", pd, md)
	id, _ := st.InsertBook(ctx, &store.Book{Title: "B", FileHash: docA, FileSize: 1})
	st.AddAlias(ctx, docA, id)
	st.AddAlias(ctx, docB, id)
	mux := http.NewServeMux()
	(&Handler{Store: st, Devices: auth.Devices{Store: st, Allowed: auth.ParseAllowed("ben")}}).Mount(mux, "/kosync")
	sum := md5.Sum([]byte(pw))
	return &client{t, mux, st, hex.EncodeToString(sum[:])}
}

func (c *client) do(method, path, body string) (int, map[string]any) {
	c.t.Helper()
	r := httptest.NewRequest(method, "/kosync"+path, strings.NewReader(body))
	r.Header.Set("x-auth-user", "ben")
	r.Header.Set("x-auth-key", c.key)
	w := httptest.NewRecorder()
	c.mux.ServeHTTP(w, r)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// The bodies are what KOReaderSyncClient::updateProgress builds in firmware
// 2.0.0 for each Server Type, with Send Metadata on.
func TestServerTypes(t *testing.T) {
	const base = `"progress":"/body/DocFragment[8]/body/p[4]/text()[1].96","percentage":0.5,"device":"CrossPoint","device_id":"id"`
	const core = `"filename":"b.epub","title":"The Title","authors":"An Author"`
	const position = `"position":{"pctQ":500000,"spine":7,"page":143,"pages":412,"para":96,"xpath":"/body/DocFragment[8]/body/p[4]/text()[1].96"}`
	types := []struct {
		name, body string
		rich       bool
	}{
		{"KoSync", `{"document":"%s","metadata":{` + core + `},` + base + `}`, false},
		{"CrossPoint", `{"document":"%s","metadata":{` + core + `},` + base + `,` + position + `}`, true},
		{"Other", `{"document":"%s","metadata":{` + core + `,"isbn":"9780000000000","asin":"B000","series":"S","series_index":2.5,"bookfusion_id":"36835"},` + base + `,` + position + `}`, true},
	}
	for _, tt := range types {
		t.Run(tt.name, func(t *testing.T) {
			c := newClient(t)
			if code, out := c.do("PUT", "/syncs/progress", fmt.Sprintf(tt.body, docU)); code != 200 || out["timestamp"] == nil {
				t.Fatalf("put: %d %v", code, out)
			}
			code, out := c.do("GET", "/syncs/progress/"+docU+"?position_kinds=locator,percentage", "")
			if code != 200 || out["percentage"] != 0.5 {
				t.Fatalf("get: %d %v", code, out)
			}
			pos, has := out["position"].(map[string]any)
			if has != tt.rich {
				t.Fatalf("position = %v, want rich=%v", out["position"], tt.rich)
			}
			if tt.rich && (pos["spine"] != 7.0 || pos["page"] != 143.0 || pos["pages"] != 412.0 || pos["para"] != 96.0 || pos["pctQ"] != 500000.0 || pos["xpath"] == nil) {
				t.Errorf("position: %v", pos)
			}
			u, _ := c.st.UserByName(context.Background(), "ben")
			um, err := c.st.UnmatchedProgress(context.Background(), u.ID)
			if err != nil || len(um) != 1 || um[0].Title != "The Title" || um[0].Authors != "An Author" || um[0].Filename != "b.epub" {
				t.Errorf("metadata: %v %+v", err, um)
			}
		})
	}
}

func TestPositionStaysTrue(t *testing.T) {
	c := newClient(t)
	const rich = `{"document":"%s","progress":"/x","percentage":0.5,"device":"d","device_id":"D","position":{"pctQ":500000,"spine":7,"page":1,"pages":2}}`
	put := func(body string) {
		t.Helper()
		if code, out := c.do("PUT", "/syncs/progress", body); code != 200 {
			t.Fatalf("put: %d %v", code, out)
		}
	}
	put(fmt.Sprintf(rich, docA))
	if _, out := c.do("GET", "/syncs/progress/"+docB, ""); out["position"] != nil || out["progress"] != "/x" {
		t.Errorf("another file got layout hints: %v", out)
	}
	if _, out := c.do("GET", "/syncs/progress/"+docA, ""); out["position"] == nil {
		t.Errorf("own file lost its position: %v", out)
	}
	// KOReader moves on in the same document: the old hints must go.
	put(`{"document":"` + docA + `","progress":"/y","percentage":0.6,"device":"k","device_id":"K"}`)
	if _, out := c.do("GET", "/syncs/progress/"+docA, ""); out["position"] != nil || out["progress"] != "/y" {
		t.Errorf("stale position: %v", out)
	}
	// Bad extensions cost the extension, not the sync.
	for _, ext := range []string{
		`"position":{"pctQ":1000001,"spine":1,"page":1,"pages":1}`,
		`"position":{"pctQ":1,"spine":70000,"page":1,"pages":1}`,
		`"position":{"pctQ":1,"page":1,"pages":1}`,
		`"position":"nope"`,
		`"position":{"pctQ":1,"spine":1,"page":1,"pages":1,"xpath":"` + strings.Repeat("x", 121) + `"}`,
		`"metadata":"nope"`,
		`"metadata":{"title":7,"series_index":"x"}`,
	} {
		put(`{"document":"` + docA + `","progress":"/z","percentage":0.7,` + ext + `}`)
		if _, out := c.do("GET", "/syncs/progress/"+docA, ""); out["position"] != nil || out["progress"] != "/z" {
			t.Errorf("%s: %v", ext, out)
		}
	}
}

func TestMetadataKeepsWhatIsLeftOut(t *testing.T) {
	c := newClient(t)
	put := func(meta string) {
		t.Helper()
		if code, out := c.do("PUT", "/syncs/progress", `{"document":"`+docU+`","progress":"/x","percentage":0.1,"metadata":`+meta+`}`); code != 200 {
			t.Fatalf("put: %d %v", code, out)
		}
	}
	put(`{"title":"T","authors":"A"}`)
	put(`{"filename":"f.epub","title":""}`)
	u, _ := c.st.UserByName(context.Background(), "ben")
	um, _ := c.st.UnmatchedProgress(context.Background(), u.ID)
	if len(um) != 1 || um[0].Title != "T" || um[0].Authors != "A" || um[0].Filename != "f.epub" {
		t.Errorf("%+v", um)
	}
}

// clippingJSON is the body ClippingSync.cpp's encode() builds.
func clippingJSON(id, text string) string {
	return fmt.Sprintf(`{"items":[{"id":%q,"spine":3,"start_page":1,"end_page":2,"pages":40,"start_word":5,"end_word":22,"words":30,"para":96,"chapter":"Ch","text":%q,"created_at":1752300000,"layout_signature":77,"start_offset":10,"end_offset":20}]}`, id, text)
}

// checkDecodable applies the checks of ClippingSync.cpp's decode(), which
// fails the whole sync on any item it dislikes.
func checkDecodable(t *testing.T, it map[string]any) {
	t.Helper()
	id, _ := it["id"].(string)
	d, ok := it["deleted"].(float64)
	if id == "" || !ok || d > 1 {
		t.Fatalf("id or deleted: %v", it)
	}
	if d == 1 {
		return
	}
	for _, k := range []string{"revision", "spine", "start_page", "end_page", "pages", "start_word", "end_word", "words", "created_at", "layout_signature"} {
		if _, ok := it[k].(float64); !ok {
			t.Errorf("%s is not a number: %v", k, it)
		}
	}
	if s, _ := it["text"].(string); s == "" {
		t.Errorf("no text: %v", it)
	}
}

// sync runs the pull loop of clippingSync::run and returns id to text, with
// tombstones as "".
func (c *client) sync(doc string) map[string]string {
	c.t.Helper()
	got := map[string]string{}
	cursor := 0.0
	for {
		code, out := c.do("GET", fmt.Sprintf("/api/v1/clippings/%s?limit=1&format=reader&cursor=%d", doc, int64(cursor)), "")
		if code != 200 {
			c.t.Fatalf("pull: %d %v", code, out)
		}
		next, ok := out["cursor"].(float64)
		more, okMore := out["more"].(bool)
		items, okItems := out["items"].([]any)
		if !ok || !okMore || !okItems || len(items) > 1 || next < cursor || (len(items) > 0 && next <= cursor) || (more && len(items) == 0) {
			c.t.Fatalf("pagination the firmware refuses: %v", out)
		}
		for _, raw := range items {
			it := raw.(map[string]any)
			checkDecodable(c.t, it)
			text, _ := it["text"].(string)
			if it["deleted"] == 1.0 {
				text = ""
			}
			got[it["id"].(string)] = text
		}
		cursor = next
		if !more {
			return got
		}
	}
}

func TestClippingSync(t *testing.T) {
	c := newClient(t)
	base := "/api/v1/clippings/"

	// The probe, on a book with nothing yet.
	code, out := c.do("GET", base+docA+"?cursor=0&limit=1&format=reader", "")
	if code != 200 || out["sync_version"] != 2.0 || out["cursor"] != 0.0 || out["more"] != false {
		t.Fatalf("probe: %d %v", code, out)
	}
	if items, ok := out["items"].([]any); !ok || len(items) != 0 {
		t.Fatalf("items must be an array: %v", out)
	}

	for _, id := range []string{"one", "two", "three"} {
		if code, out := c.do("PUT", base+docA, clippingJSON(id, "quote "+id)); code != 200 || out["accepted"] != 1.0 {
			t.Fatalf("upload %s: %d %v", id, code, out)
		}
	}
	// An older copy of the book sees them, and a sideloaded book does not.
	if got := c.sync(docB); len(got) != 3 || got["two"] != "quote two" {
		t.Errorf("via alias: %v", got)
	}
	if got := c.sync(docU); len(got) != 0 {
		t.Errorf("other document: %v", got)
	}

	// Deleted from the alias: one row, a tombstone, and no way back.
	if code, out := c.do("PUT", base+docB, `{"items":[{"id":"two","deleted":1}]}`); code != 200 || out["accepted"] != 1.0 {
		t.Fatalf("delete: %d %v", code, out)
	}
	code, out = c.do("PUT", base+docA, clippingJSON("two", "resurrected"))
	if code != 200 || out["accepted"] != 1.0 {
		t.Fatalf("late upload must look accepted: %d %v", code, out)
	}
	got := c.sync(docA)
	if len(got) != 3 || got["two"] != "" || got["one"] != "quote one" {
		t.Errorf("after delete: %v", got)
	}
	// A device with a cursor past the first two still hears of the delete.
	_, out = c.do("GET", base+docA+"?cursor=3&format=reader", "")
	if items := out["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != "two" {
		t.Errorf("delta: %v", out)
	}

	u, _ := c.st.UserByName(context.Background(), "ben")
	id, _ := c.st.BookByHash(context.Background(), docA)
	live, err := c.st.BookClippings(context.Background(), u.ID, id)
	if err != nil || len(live) != 2 {
		t.Errorf("book clippings: %v %+v", err, live)
	}
}

func TestClippingRejects(t *testing.T) {
	c := newClient(t)
	good := `"id":"x","spine":1,"text":"t"`
	for _, items := range []string{
		`[]`,
		`[{"spine":1,"text":"t"}]`,
		`[{"id":"has space","spine":1,"text":"t"}]`,
		`[{"id":"` + strings.Repeat("x", 65) + `","spine":1,"text":"t"}]`,
		`[{"id":"x","text":"t"}]`,
		`[{"id":"x","spine":1,"text":""}]`,
		`[{"id":"x","spine":70000,"text":"t"}]`,
		`[{"id":"x","spine":1,"pages":70000,"text":"t"}]`,
		`[{"id":"x","spine":1,"text":"a\u0000b"}]`,
		`[{"id":"x","spine":1,"text":"` + strings.Repeat("x", 4097) + `"}]`,
		`[{` + good + `,"start_offset":1}]`,
		`[{` + good + `,"start_offset":5,"end_offset":5}]`,
		`[{` + good + `,"start_offset":1,"end_offset":4294967295}]`,
		`[{"id":"x","deleted":2}]`,
		`[{"id":"ok","spine":1,"text":"t"},{"id":"bad","text":"t"}]`, // all or nothing
	} {
		if code, out := c.do("PUT", "/api/v1/clippings/"+docA, `{"items":`+items+`}`); code != 400 {
			t.Errorf("%s: %d %v", items, code, out)
		}
	}
	if got := c.sync(docA); len(got) != 0 {
		t.Errorf("a refused batch wrote: %v", got)
	}
	if code, _ := c.do("GET", "/api/v1/clippings/"+docA+"?cursor=-1", ""); code != 400 {
		t.Errorf("negative cursor: %d", code)
	}
	r := httptest.NewRequest("GET", "/kosync/api/v1/clippings/"+docA, nil)
	w := httptest.NewRecorder()
	c.mux.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Errorf("no auth: %d", w.Code)
	}
}

func TestClippingsArePerUser(t *testing.T) {
	c := newClient(t)
	c.do("PUT", "/api/v1/clippings/"+docA, clippingJSON("one", "mine"))
	ctx := context.Background()
	other, _ := c.st.EnsureUser(ctx, "krissi")
	if got, _, err := c.st.ClippingsSince(ctx, other.ID, docA, 0, 10); err != nil || len(got) != 0 {
		t.Errorf("leaked: %v %v", err, got)
	}
}

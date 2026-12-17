//go:build windows

package transport

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"autodevjapan/shared-todo-cloud/internal/assetio"
	"autodevjapan/shared-todo-cloud/internal/store"
)

type historyLab struct {
	rollbackPairs
	db      *store.Store
	client  *Client
	traffic historyTraffic
}

// Count the requests independently of the resulting snapshot. Failing the
// second segment is useful because the first one has already been published.
type historyTraffic struct {
	mu          sync.Mutex
	fetched     []string
	writes      int
	failSHA     string
	loseRestore bool
}

func (h *historyTraffic) observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		fail := false
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/assets/") {
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/assets/")
			h.fetched = append(h.fetched, id)
			fail = id == h.failSHA
		}
		if r.URL.Path == "/api/v1/commit" || (r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/assets/")) {
			h.writes++
		}
		lost := h.loseRestore
		h.mu.Unlock()
		if lost && r.URL.Path == "/api/v1/commit" {
			next.ServeHTTP(httptest.NewRecorder(), r)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if lost && strings.HasPrefix(r.URL.Path, "/api/v1/operations/") {
			fail = true
		}
		if fail {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *historyTraffic) dropReply(b bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.loseRestore = b
}

func (h *historyTraffic) fail(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.failSHA = id
}

func (h *historyTraffic) check(t *testing.T, expected ...string) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if !reflect.DeepEqual(h.fetched, expected) {
		t.Fatalf("unexpected asset sequence: got %v, want %v", h.fetched, expected)
	}
	h.fetched = nil
}

func (h *historyTraffic) writeCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.writes
}

func (pairs rollbackPairs) newLab(t *testing.T, rows ...json.RawMessage) *historyLab {
	t.Helper()
	l := &historyLab{rollbackPairs: pairs}
	l.db, l.client = newAssetServer(t, store.UpdateRequest{RequestID: "history-seed", Upserts: rows}, func(_ *store.Store, next http.Handler) http.Handler {
		return l.traffic.observe(next)
	})
	return l
}

func (l *historyLab) reader(t *testing.T, id string) *historyReader {
	t.Helper()
	return newHistoryReader(t, l.client, id, l.current)
}

func historyErrorMatches(stderr []byte, reason string) bool {
	line := strings.TrimSpace(string(stderr))
	if strings.ContainsAny(line, "\r\n") {
		return false
	}
	switch reason {
	case "os error 2":
		// The Windows message is localized. Match the complete Rust OS error
		// suffix from the history reader, never the prefix of e.g. error 206.
		detail, ok := strings.CutPrefix(line, "todo_history: ")
		message, found := strings.CutSuffix(detail, " (os error 2)")
		return ok && found && message != "" && !strings.Contains(message, "(os error ")
	case "todo_store_too_large":
		return strings.HasPrefix(line, reason+": ")
	case "todo_remote_cache_revision_mismatch":
		return line == "todo_store_io: "+reason
	default:
		return line == "todo_history: "+reason
	}
}

func (pc *historyReader) refuse(t *testing.T, reason string, args ...string) {
	t.Helper()
	code, out, errOut := runRustCLIOutcome(t, pc.pair.cli, pc.home, args...)
	if code != 1 || len(out) != 0 || !historyErrorMatches(errOut, reason) {
		t.Fatalf("%s: expected refusal (%s), got exit %d, stdout bytes %d", args[0], reason, code, len(out))
	}
}

func (pc *historyReader) edit(t *testing.T, note string) {
	t.Helper()
	path := filepath.Join(pc.home, "text.txt")
	historyMust(t, os.WriteFile(path, []byte(note), 0600))
	pc.ok(t, "edit", "1", "--note-file", path)
}

func (l *historyLab) snapshot(t *testing.T) store.Snapshot {
	t.Helper()
	s, err := l.db.Snapshot()
	historyMust(t, err)
	return s
}

func (l *historyLab) noSave(t *testing.T, fn func()) {
	t.Helper()
	old := l.snapshot(t)
	writes := l.traffic.writeCount()
	fn()
	now := l.snapshot(t)
	if now.Revision != old.Revision || now.StateID != old.StateID || !bytes.Equal(old.Document, now.Document) || writes != l.traffic.writeCount() {
		t.Fatal("read, retry or refusal modified the ledger or submitted data")
	}
}

func (l *historyLab) synced(t *testing.T, pc *historyReader) {
	t.Helper()
	s := l.snapshot(t)
	raw, meta, err := loadCacheEntry(pc.cache())
	historyMust(t, err)
	if meta.StateID != s.StateID || meta.Revision != s.Revision || meta.SHA256 != digest(raw) || meta.Bytes != int64(len(raw)) || needsFresh(pc.cache()) {
		t.Fatal("cache identity, digest or pending status is stale")
	}
	// An incremental HTTP response can escape <, > and &. Compare the decoded
	// document (including array order and number spellings) and the cache's
	// own raw digest. Asset files must still match the remote bytes exactly.
	if !equalHistoryJSON(s.Document, raw) {
		t.Fatal("cache differs from server")
	}
}

func equalHistoryJSON(a, b []byte) bool {
	left, err := historyValue(a)
	if err != nil {
		return false
	}
	right, err := historyValue(b)
	return err == nil && reflect.DeepEqual(left, right)
}

func historyValue(b []byte) (any, error) {
	if !json.Valid(b) {
		return nil, fmt.Errorf("invalid JSON in history fixture")
	}
	var v any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	err := d.Decode(&v)
	return v, err
}

type historyRef struct {
	File, SHA256, Domain string
	Entries, Bytes       int
	TodoID               int64 `json:"todo_id"`
}

func (ref historyRef) path(pc *historyReader) string {
	return filepath.Join(pc.home, "note-history-v1", ref.File)
}

func (ref historyRef) absent(t *testing.T, pc *historyReader) {
	t.Helper()
	if _, err := os.Stat(ref.path(pc)); !os.IsNotExist(err) {
		t.Fatal("unexpected local segment")
	}
}

func (ref historyRef) verify(t *testing.T, l *historyLab, pc *historyReader) {
	t.Helper()
	if ref.File != fmt.Sprintf("%d-%s.json", ref.TodoID, ref.SHA256) || ref.Domain != assetio.HistoryDomain {
		t.Fatal("bad archive reference")
	}
	raw := read(t, ref.path(pc))
	remote, err := l.db.Asset(ref.SHA256)
	historyMust(t, err)
	if ref.Bytes != len(raw) || digest(raw) != ref.SHA256 || !bytes.Equal(raw, remote.Bytes) {
		t.Fatal("local and remote bytes differ")
	}
	var body struct {
		Domain  string
		TodoID  int64 `json:"todo_id"`
		Entries []json.RawMessage
	}
	historyMust(t, json.Unmarshal(raw, &body))
	if ref.Entries <= 0 || body.Domain != ref.Domain || body.TodoID != ref.TodoID || len(body.Entries) != ref.Entries {
		t.Fatal("incorrect archive header or entry count")
	}
}

func (l *historyLab) fields(t *testing.T, id int64) map[string]json.RawMessage {
	t.Helper()
	row, err := l.db.Item(id)
	historyMust(t, err)
	var fields map[string]json.RawMessage
	historyMust(t, json.Unmarshal(row.Item, &fields))
	return fields
}

func (l *historyLab) refs(t *testing.T, id int64, count int) []historyRef {
	t.Helper()
	var refs []historyRef
	historyMust(t, json.Unmarshal(l.fields(t, id)["note_history_archives"], &refs))
	if len(refs) != count {
		t.Fatalf("got %d segments, want %d", len(refs), count)
	}
	for _, ref := range refs {
		if ref.TodoID != id {
			t.Fatal("wrong item in reference")
		}
	}
	return refs
}

func sameEntries(t *testing.T, got, want []json.RawMessage) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d entries, want %d", len(got), len(want))
	}
	for i := range want {
		if !equalHistoryJSON(got[i], want[i]) {
			t.Fatalf("changed history entry %d", i)
		}
	}
}

// Compare scalar fields as JSON tokens. Missing keys must not decode to
// false or zero, and only an explicit null can mark the last page.
func requireHistoryFields(raw []byte, want map[string]any) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	for name, value := range want {
		if !bytes.Equal(fields[name], wire(value)) {
			return nil, fmt.Errorf("missing or incorrect history field %q", name)
		}
	}
	return fields, nil
}

func checkHistoryPage(raw []byte, id, offset, limit int, want []json.RawMessage) error {
	if offset < 0 || offset > len(want) || limit < 1 {
		return fmt.Errorf("invalid history request")
	}
	end := offset + min(limit, len(want)-offset)
	var next any
	if end < len(want) {
		next = end
	}
	fields, err := requireHistoryFields(raw, map[string]any{
		"id": id, "offset": offset, "total": len(want), "next_offset": next,
	})
	if err != nil {
		return err
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(fields["entries"], &entries); err != nil || entries == nil || len(entries) != end-offset {
		return fmt.Errorf("incorrect history entries at offset %d", offset)
	}
	for i, b := range entries {
		if !equalHistoryJSON(b, want[offset+i]) {
			return fmt.Errorf("changed history entry %d", offset+i)
		}
	}
	return nil
}

func (pc *historyReader) page(t *testing.T, id, offset, limit int, want []json.RawMessage) {
	t.Helper()
	raw := pc.ok(t, "history", strconv.Itoa(id), "--offset", strconv.Itoa(offset), "--limit", strconv.Itoa(limit))
	historyMust(t, checkHistoryPage(raw, id, offset, limit, want))
}

func (pc *historyReader) pages(t *testing.T, id int, want []json.RawMessage, limit int) {
	t.Helper()
	// Advance only after checking the server's exact next_offset for each page.
	for offset := 0; ; offset += limit {
		pc.page(t, id, offset, limit, want)
		if len(want)-offset <= limit {
			return
		}
	}
}

func checkRestoreReceipt(raw []byte, id int, apply bool, archived int) error {
	_, err := requireHistoryFields(raw, map[string]any{
		"id": id, "apply": apply, "saved": apply && archived > 0, "restored_entries": archived,
	})
	return err
}

func (pc *historyReader) restore(t *testing.T, id int, apply bool, archived int) {
	t.Helper()
	args := []string{"restore-history", strconv.Itoa(id)}
	if apply {
		args = append(args, "--apply")
	}
	historyMust(t, checkRestoreReceipt(pc.ok(t, args...), id, apply, archived))
}

func historyRows() ([]json.RawMessage, []json.RawMessage) {
	// The first segment is longer than one maximum page. Duplicate text
	// straddles the boundary and a later ordinary edit leaves an inline tail.
	var entries []json.RawMessage
	for i := range 101 {
		entries = append(entries, wire(map[string]any{
			"note": fmt.Sprintf("履歴 %03d\r\n複数行\t🗂 <&>", i),
			"Meta": nil, "meta": false, "count": int64(9007199254740993),
		}))
	}
	entries[100] = wire(map[string]any{"note": "重複", "updated": "2026-01-01 09:00"})
	return []json.RawMessage{
		wire(map[string]any{
			"id": 1, "project": "demo", "title": "History fixture", "status": "wait", "wait_on": []int{2}, "note": "重複",
			"updated": "2026-01-01 09:00", "note_history": entries, "lastJob": nil, "lastjob": false,
		}),
		wire(map[string]any{"id": 2, "project": "demo", "title": "Separate item", "status": "todo", "note": "other",
			"note_history": []any{map[string]any{"note": "other-row"}}}),
	}, entries
}

func (l *historyLab) inline(t *testing.T) []json.RawMessage {
	t.Helper()
	var tail []json.RawMessage
	historyMust(t, json.Unmarshal(l.fields(t, 1)["note_history"], &tail))
	return tail
}

func (pairs rollbackPairs) seedHistory(t *testing.T) (*historyLab, []json.RawMessage, []historyRef) {
	t.Helper()
	rows, want := historyRows()
	l := pairs.newLab(t, rows...)
	w := l.reader(t, "writer")
	w.ok(t, "archive-history", "1", "--apply")
	w.edit(t, "次のメモ")
	sameEntries(t, l.inline(t), want[100:])
	want = append(want, want[100])
	w.ok(t, "archive-history", "1", "--apply")
	w.edit(t, "最新")
	tail := l.inline(t)
	if len(tail) != 1 || !bytes.Contains(tail[0], []byte("次のメモ")) {
		t.Fatal("unexpected inline tail")
	}
	want = append(want, tail...)
	w.ok(t, "archive-history", "2", "--apply")
	refs := l.refs(t, 1, 2)
	for _, r := range refs {
		r.verify(t, l, w)
	}
	l.synced(t, w)
	l.traffic.check(t)
	return l, want, refs
}

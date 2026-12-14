package transport

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"autodevjapan/shared-todo-cloud/internal/httpapi"
	"autodevjapan/shared-todo-cloud/internal/store"
)

func TestRustCLIConfirmedDoneSurvivesStaleCache(t *testing.T) {
	cli, bridge := os.Getenv("TODO_REMOTE_TEST_CLI"), os.Getenv("TODO_REMOTE_TEST_BRIDGE")
	if cli == "" || bridge == "" {
		t.Skip("fresh CLI and bridge fixture binaries not supplied")
	}
	ledger, err := store.Open(filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ledger.Close() })
	seed, err := ledger.Update(store.UpdateRequest{
		RequestID: "confirmed-done-seed",
		Upserts:   []json.RawMessage{json.RawMessage(`{"id":1,"project":"demo","title":"fixture","status":"done","progress":100,"note":"completed","updated":"2000-01-01 00:00"}`)},
		Meta:      json.RawMessage(`{"next_id":2,"projects":{"demo":"C:/fixture"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("s", 40)
	api, err := httpapi.New(ledger, httpapi.Config{AdminToken: strings.Repeat("a", 40), SyncToken: token})
	if err != nil {
		t.Fatal(err)
	}
	var changeFetchFailed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/changes" {
			rev, _, err := ledger.Version()
			if err == nil && rev > seed.Revision && changeFetchFailed.CompareAndSwap(false, true) {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		api.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	client, err := NewClient(server.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	path := cachePath(t)
	home := filepath.Dir(path)
	credentials := filepath.Join(home, "fixture.dpapi")
	if err := SaveConfig(credentials, Config{BaseURL: server.URL, SyncToken: token, ClientID: "done-fixture-pc", CachePath: path}); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(filepath.Join(home, "todo.remote.json"), wire(map[string]string{"bridge": bridge, "credentials": credentials})); err != nil {
		t.Fatal(err)
	}
	if err := begin(t, client, path).Close(); err != nil {
		t.Fatal(err)
	}
	before := read(t, path)
	code, out, errOut := runRustCLIOutcome(t, cli, home, "done", "1", "--note", "completed")
	if code != 0 || len(out) != 0 {
		t.Fatalf("confirmed done exposed as failed: exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	if !changeFetchFailed.Load() || !bytes.Equal(read(t, path), before) || !needsFresh(path) {
		t.Fatal("failed change fetch must leave the old cache with durable pending refresh")
	}
	item, err := ledger.Item(1)
	if err != nil || item.Revision != seed.Revision+1 {
		t.Fatalf("completion did not commit one revision: %d, %v", item.Revision, err)
	}
	var row struct {
		Status   string
		Note     string
		Progress int
		Updated  string
	}
	if err := json.Unmarshal(item.Item, &row); err != nil || row.Status != "done" || row.Note != "completed" || row.Progress != 100 ||
		row.Updated == "" || row.Updated == "2000-01-01 00:00" {
		t.Fatalf("Cloud completion differs: %+v, %v", row, err)
	}
	if code, _, _ := runRustCLIOutcome(t, cli, home, "list", "demo"); code != 0 {
		t.Fatal("normal read could not reconcile confirmed done")
	}
	cache, rev, err := loadCache(path)
	if err != nil || rev != item.Revision || needsFresh(path) || !bytes.Equal(cache.items[1], item.Item) {
		t.Fatal("cache did not catch up through a normal read")
	}
	if rev, _, err := ledger.Version(); err != nil || rev != item.Revision {
		t.Fatal("cache reconciliation retried the domain write")
	}
}

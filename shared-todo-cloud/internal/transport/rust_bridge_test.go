package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"autodevjapan/shared-todo-cloud/internal/httpapi"
	"autodevjapan/shared-todo-cloud/internal/store"
)

// This opt-in fixture uses freshly built test binaries, never installed tools.
// Supply TODO_REMOTE_TEST_CLI and TODO_REMOTE_TEST_BRIDGE to run it.
func TestRustCLIToProtectedGoBridgeTransaction(t *testing.T) {
	cli, bridge := os.Getenv("TODO_REMOTE_TEST_CLI"), os.Getenv("TODO_REMOTE_TEST_BRIDGE")
	if cli == "" || bridge == "" {
		t.Skip("fresh CLI and bridge fixture binaries not supplied")
	}
	l, c := newLedger(t)
	path := cachePath(t)
	home := filepath.Dir(path)
	credentials := filepath.Join(home, "fixture.dpapi")
	if err := SaveConfig(credentials, Config{BaseURL: c.base, SyncToken: "fixture-token", ClientID: "fixture-pc", CachePath: path}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "todo.remote.json"), wire(map[string]string{"bridge": bridge, "credentials": credentials}), 0600); err != nil {
		t.Fatal(err)
	}
	localHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(localHome, "todo.json"), []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(dir string, args ...string) ([]byte, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, cli, args...)
		hideCommand(cmd)
		cmd.Env = append(os.Environ(), "CC_TODO_HOME="+dir, "CC_TODO_JOBS="+dir)
		return cmd.CombinedOutput()
	}
	expected, err := run(localHome, "progress", "1", "42")
	if err != nil {
		t.Fatal("fixture local CLI failed")
	}
	actual, err := run(home, "progress", "1", "42")
	if err != nil {
		t.Fatalf("fixture remote CLI failed: %s", actual)
	}
	if !bytes.Equal(expected, actual) {
		t.Fatal("remote changed legacy stdout")
	}
	d, rev, err := loadCache(path)
	if err != nil || rev != 2 {
		t.Fatal("remote cache revision not committed")
	}
	var item map[string]json.RawMessage
	_ = json.Unmarshal(d.items[1], &item)
	if string(item["progress"]) != "42" || string(item["lastJob"]) != `"UPPER"` || string(item["lastjob"]) != "null" || string(item["spec"]) != `"C:/fixture/original.md"` {
		t.Fatal("Rust transaction lost original fields")
	}
	for _, fragment := range []string{`9007199254740993`, `1.2300e-7`, `0.10000000000000001`} {
		if !bytes.Contains(read(t, path), []byte(fragment)) {
			t.Fatal("Rust round trip altered an untouched original number")
		}
	}
	// Reacquire at the new server revision and serialize simultaneous processes.
	done := make(chan error, 2)
	go func() { _, err := run(home, "progress", "1", "43"); done <- err }()
	go func() { _, err := run(home, "progress", "2", "44"); done <- err }()
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil {
			t.Fatal("concurrent CLI failed")
		}
	}
	_, rev, err = loadCache(path)
	if err != nil || rev != 4 {
		t.Fatal("reacquired revision was stale")
	}
	l.mu.Lock()
	released := l.releases
	l.commitStatus = 503
	l.mu.Unlock()
	if released != 3 {
		t.Fatal("Rust guard did not release lease before returning")
	}
	original, revision := read(t, path), read(t, path+".remote-revision")
	if _, err := run(home, "progress", "1", "45"); err == nil {
		t.Fatal("failed remote commit reported success")
	}
	if !bytes.Equal(read(t, path), original) || !bytes.Equal(read(t, path+".remote-revision"), revision) {
		t.Fatal("Rust fell back to local write")
	}
	l.mu.Lock()
	l.commitStatus = 0
	l.mu.Unlock()
	if _, err := run(home, "progress", "999", "10"); err == nil {
		t.Fatal("legacy validation was bypassed")
	}
	if !bytes.Equal(read(t, path), original) {
		t.Fatal("invalid command mutated cache")
	}
	l.mu.Lock()
	released = l.releases
	l.mu.Unlock()
	if released != 5 {
		t.Fatal("error or validation exit leaked remote lease")
	}
	pending, err := filepath.Glob(filepath.Join(home, ".todo-remote-*"))
	if err != nil || len(pending) != 0 {
		t.Fatal("candidate cleanup failed")
	}
}

func TestRustSchedulerAndQuestionWriterUseSameRemoteTransaction(t *testing.T) {
	bridge := os.Getenv("TODO_REMOTE_TEST_BRIDGE")
	for _, fixture := range []struct{ env, filter, field string }{
		{"TODO_REMOTE_TEST_SCHEDULER", "common::remote_tests::bridge_transaction_fixture", "scheduler_fixture"},
		{"TODO_REMOTE_TEST_ASK", "core::remote_tests::bridge_transaction_fixture", "ask_fixture"},
	} {
		t.Run(fixture.field, func(t *testing.T) {
			binary := os.Getenv(fixture.env)
			if binary == "" || bridge == "" {
				t.Skip("fresh Rust writer fixture binary not supplied")
			}
			l, c := newLedger(t)
			path := cachePath(t)
			home := filepath.Dir(path)
			credentials := filepath.Join(home, "fixture.dpapi")
			if err := SaveConfig(credentials, Config{BaseURL: c.base, SyncToken: "fixture-token", ClientID: "fixture-pc", CachePath: path}); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, "todo.remote.json"), wire(map[string]string{"bridge": bridge, "credentials": credentials}), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary, "--exact", fixture.filter, "--ignored", "--nocapture")
			hideCommand(cmd)
			cmd.Env = append(os.Environ(), "TODO_REMOTE_FIXTURE_HOME="+home)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("Rust writer failed: %s", out)
			}
			if !bytes.Contains(out, []byte("1 passed")) {
				t.Fatal("Rust writer fixture did not run")
			}
			d, revision, err := loadCache(path)
			if err != nil || revision != 2 || !bytes.Contains(d.items[1], []byte(fixture.field)) {
				t.Fatal("writer bypassed remote authority")
			}
			l.mu.Lock()
			defer l.mu.Unlock()
			if l.commits != 1 || l.releases != 1 {
				t.Fatal("writer did not commit and release exactly once")
			}
		})
	}
}

func runRustCLIOutcome(t *testing.T, cli, home string, args ...string) (int, []byte, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, args...)
	hideCommand(cmd)
	cmd.Env = append(os.Environ(), "CC_TODO_HOME="+home, "CC_TODO_JOBS="+home)
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	cmd.WaitDelay = 2 * time.Second
	started := time.Now()
	err := cmd.Run()
	elapsed := time.Since(started)
	code := -1
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	timedOut := ctx.Err() != nil
	summary := historyDiagnostic(args, code, errOut.Bytes(), elapsed, timedOut)
	if timedOut {
		t.Fatal(summary)
	}
	if _, exited := err.(*exec.ExitError); err != nil && !exited {
		t.Fatalf("%s (command did not complete normally)", summary)
	}
	t.Log(summary)
	return code, out.Bytes(), errOut.Bytes()
}

func TestRustCLIConfirmedAddCacheFailureDoesNotReportFailedAdd(t *testing.T) {
	cli, bridge := os.Getenv("TODO_REMOTE_TEST_CLI"), os.Getenv("TODO_REMOTE_TEST_BRIDGE")
	if cli == "" || bridge == "" {
		t.Skip("fresh CLI and bridge fixture binaries not supplied")
	}
	l, c := newLedger(t)
	path := cachePath(t)
	home := filepath.Dir(path)
	cfg := activateFixture(t, c, path)
	marker := filepath.Join(home, "todo.remote.json")
	if err := atomicWrite(marker, wire(map[string]string{"bridge": bridge, "credentials": filepath.Join(home, "fixture.dpapi")})); err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	l.changeFailAt = 1
	l.mu.Unlock()
	code, out, errOut := runRustCLIOutcome(t, cli, home, "add", "demo", "fixture-confirmed-add")
	if code != 0 || !bytes.Equal(out, []byte("added 3\n")) {
		t.Fatalf("confirmed add was exposed as failed: exit=%d stderr=%s", code, errOut)
	}
	if !needsFresh(cfg.CachePath) {
		t.Fatal("confirmed add lost durable cache invalidation")
	}
	code, _, _ = runRustCLIOutcome(t, cli, home, "list", "demo")
	if code != 0 {
		t.Fatal("next CLI did not reconcile confirmed add")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.commits != 1 || len(l.doc.items) != 3 {
		t.Fatal("cache failure duplicated add")
	}
}
func TestRustCLIUnconfirmedHasDistinctExitAndResolvesBeforeNextCommand(t *testing.T) {
	cli, bridge := os.Getenv("TODO_REMOTE_TEST_CLI"), os.Getenv("TODO_REMOTE_TEST_BRIDGE")
	if cli == "" || bridge == "" {
		t.Skip("fresh CLI and bridge fixture binaries not supplied")
	}
	l, c := newLedger(t)
	path := cachePath(t)
	home := filepath.Dir(path)
	_ = activateFixture(t, c, path)
	if err := atomicWrite(filepath.Join(home, "todo.remote.json"), wire(map[string]string{"bridge": bridge, "credentials": filepath.Join(home, "fixture.dpapi")})); err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	l.dropAllReplies = true
	l.operationStatus = 503
	l.mu.Unlock()
	code, out, errOut := runRustCLIOutcome(t, cli, home, "progress", "1", "42")
	if code != 76 || len(out) != 0 || !bytes.Contains(errOut, []byte(`"error":"todo_remote_commit_unconfirmed"`)) {
		t.Fatal("unknown result became generic exit1/retry or false success")
	}
	code, _, _ = runRustCLIOutcome(t, cli, home, "list", "demo")
	if code != 76 {
		t.Fatal("unresolved journal allowed another command")
	}
	l.mu.Lock()
	l.dropAllReplies = false
	l.operationStatus = 0
	l.mu.Unlock()
	code, _, errOut = runRustCLIOutcome(t, cli, home, "list", "demo")
	if code != 0 {
		t.Fatalf("known operation did not recover: code=%d stderr=%s", code, errOut)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.commits != 1 {
		t.Fatal("resolution reran domain action")
	}
}

func TestRustDirectWritersPreserveUnconfirmedOutcome(t *testing.T) {
	bridge := os.Getenv("TODO_REMOTE_TEST_BRIDGE")
	for _, fixture := range []struct{ env, filter, field string }{
		{"TODO_REMOTE_TEST_SCHEDULER", "common::remote_tests::bridge_unconfirmed_fixture", "scheduler_unknown"},
		{"TODO_REMOTE_TEST_ASK", "core::remote_tests::bridge_unconfirmed_fixture", "ask_unknown"},
	} {
		t.Run(fixture.field, func(t *testing.T) {
			binary := os.Getenv(fixture.env)
			if bridge == "" || binary == "" {
				t.Skip("fresh writer fixtures not supplied")
			}
			l, c := newLedger(t)
			path := cachePath(t)
			home := filepath.Dir(path)
			_ = activateFixture(t, c, path)
			if err := atomicWrite(filepath.Join(home, "todo.remote.json"), wire(map[string]string{"bridge": bridge, "credentials": filepath.Join(home, "fixture.dpapi")})); err != nil {
				t.Fatal(err)
			}
			l.mu.Lock()
			l.commitStatus = 503
			l.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary, "--exact", fixture.filter, "--ignored", "--nocapture")
			hideCommand(cmd)
			cmd.Env = append(os.Environ(), "TODO_REMOTE_FIXTURE_HOME="+home)
			out, err := cmd.CombinedOutput()
			if err != nil || !bytes.Contains(out, []byte("1 passed")) {
				t.Fatalf("writer did not preserve outcome type: %s", out)
			}
			if bytes.Contains(read(t, path), []byte(fixture.field)) || !needsFresh(path) {
				t.Fatal("unknown result fell back to a local write or lost journal")
			}
		})
	}
}

func TestRustCLIEditAtCapacityUploadsHistoryBeforeCommit(t *testing.T) {
	testRustCLIEditAtCapacity(t, false)
}

func TestRustCLIEditWithLargerCloudSpellingStillArchives(t *testing.T) {
	testRustCLIEditAtCapacity(t, true)
}

// Fill the real PC size limit with indentation in an old history entry. This
// keeps its compact snapshot, uploaded segment and later downloads small.
func addHistoryIndentation(t *testing.T, entry map[string]any, row func() []byte) {
	t.Helper()
	const depth = 112                 // Stay below the Rust JSON deserializer's depth limit.
	const headroom = (8 << 10) + 1024 // Budget for the edit and other rows.
	nested := func(elements int) json.RawMessage {
		return json.RawMessage(strings.Repeat("[", depth) + strings.Repeat("0,", elements-1) + "0" + strings.Repeat("]", depth))
	}
	entry["fixture_padding"] = nested(1)
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, row(), "  ", " "); err != nil {
		t.Fatal(err)
	}
	if pretty.Len() >= store.MaxDocumentBytes-headroom {
		t.Fatal("expected a small history row before padding")
	}
	// Nesting is root items (2), row (1), note_history (1), entry (1),
	// plus depth. Each further zero adds a comma, LF, indentation, digit.
	elements := 1 + (store.MaxDocumentBytes-headroom-pretty.Len())/(depth+8)
	entry["fixture_padding"] = nested(elements)
	if len(row()) >= 2<<20 {
		t.Fatal("fixture should fill the pretty limit without a large raw row")
	}
}

func testRustCLIEditAtCapacity(t *testing.T, cloudSpelling bool) {
	t.Helper()
	cli, bridge := os.Getenv("TODO_REMOTE_TEST_CLI"), os.Getenv("TODO_REMOTE_TEST_BRIDGE")
	if cli == "" || bridge == "" {
		t.Skip("fresh CLI and bridge fixture binaries not supplied")
	}
	root := t.TempDir()
	ledger, err := store.Open(filepath.Join(root, "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ledger.Close() })

	firstHistory := map[string]any{"note": "", "updated": "2026-01-01 08:00", "unknown": []any{1, nil}, "precise": json.RawMessage("0.10000000000000001")}
	oldEntries := []any{firstHistory, "重複", "重複"}
	const precise = "0.100000000000000000000000000000000000000000000000000000000000000000001"
	const exactCount = 400
	row := map[string]any{
		"id": 1, "note": "before", "updated": "2026-01-01 09:00", "status": "wait",
		"spec": "specs/synthetic-existing.md", "jobs": []string{"fixture-worker"}, "wait_on": []int{2},
		"scheduler":      map[string]any{"job": "fixture-worker", "phase": "waiting"},
		"owner_reply_id": "fixture-answer", "lastJob": nil, "lastjob": false,
		"note_history": oldEntries,
	}
	if cloudSpelling {
		numbers := make([]json.RawMessage, exactCount)
		for i := range numbers {
			numbers[i] = json.RawMessage(precise)
		}
		row["original_numbers"] = numbers
		// Keep the preserved compact document below the cap even when its pretty form exceeds it.
		row["compact_values"] = make([]int, 4096)
	}
	if cloudSpelling {
		firstHistory["note"] = "small archived note"
		addHistoryIndentation(t, firstHistory, func() []byte { return wire(row) })
	} else {
		// Retain one physical 64 MiB boundary case for asset transport.
		var rowPretty bytes.Buffer
		if err := json.Indent(&rowPretty, wire(row), "  ", " "); err != nil {
			t.Fatal(err)
		}
		firstHistory["note"] = strings.Repeat("x", store.MaxDocumentBytes-(8<<10)-rowPretty.Len())
	}
	dependency := json.RawMessage("{\"id\":2,\"note\":\"untouched\",\"status\":\"todo\"}")
	_, err = ledger.Update(store.UpdateRequest{
		RequestID: "capacity-fixture-seed",
		Upserts:   []json.RawMessage{wire(row), dependency},
	})
	if err != nil {
		t.Fatal(err)
	}
	before, err := ledger.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	var beforePretty bytes.Buffer
	if err = json.Indent(&beforePretty, before.Document, "", " "); err != nil {
		t.Fatal(err)
	}
	if beforePretty.Len() > store.MaxDocumentBytes || beforePretty.Len() < store.MaxDocumentBytes-(16<<10) {
		t.Fatalf("wrong synthetic starting pretty size: %d", beforePretty.Len())
	}

	api, err := httpapi.New(ledger, httpapi.Config{AdminToken: strings.Repeat("a", 40), SyncToken: strings.Repeat("s", 40)})
	if err != nil {
		t.Fatal(err)
	}
	checked := make(chan bool, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/commit" {
			localArchives, e := filepath.Glob(filepath.Join(root, "pc", "note-history-v1", "*.json"))
			published := false
			if e == nil && len(localArchives) == 1 {
				_, e := ledger.ResolveAsset(localArchives[0])
				published = e == nil
			}
			select {
			case checked <- published:
			default:
			}
		}
		api.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	home := filepath.Join(root, "pc")
	if err = os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "todo.json")
	credentials := filepath.Join(home, "fixture.dpapi")
	err = SaveConfig(credentials, Config{
		BaseURL: server.URL, SyncToken: strings.Repeat("s", 40), ClientID: "capacity-fixture-pc", CachePath: path,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(home, "todo.remote.json"), wire(map[string]string{"bridge": bridge, "credentials": credentials}), 0600); err != nil {
		t.Fatal(err)
	}
	newNote := strings.Repeat("y", 16<<10)
	newNotePath := filepath.Join(home, "replacement.txt")
	if err = os.WriteFile(newNotePath, []byte(newNote), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, "edit", "1", "--note-file", newNotePath, "--expected-note-sha256", digest([]byte("before")))
	hideCommand(cmd)
	cmd.Env = append(os.Environ(), "CC_TODO_HOME="+home, "CC_TODO_JOBS="+home)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("remote edit at capacity failed: %v: %s", err, out)
	}
	if cloudSpelling {
		// The original Rust representation of the repeated decimals is 0.1.
		// The PC path would otherwise select the unarchived commit on that shorter size.
		shrink := exactCount * (len(precise) - len("0.1"))
		if beforePretty.Len()+len(newNote)-shrink >= store.MaxDocumentBytes ||
			beforePretty.Len()+len(newNote) <= store.MaxDocumentBytes {
			t.Fatal("fixture does not cross between Rust and Cloud sizes")
		}
	}
	select {
	case published := <-checked:
		if !published {
			t.Fatal("archive was unavailable when the root commit started")
		}
	default:
		t.Fatal("remote commit POST was never reached")
	}
	after, err := ledger.Snapshot()
	if err != nil || after.Revision != before.Revision+1 || len(after.Document) >= 64<<10 {
		t.Fatal("ordinary edit did not commit one compacted remote revision")
	}
	saved, rev, err := loadCache(path)
	if err != nil || rev != after.Revision {
		t.Fatal("verified cache did not advance with the remote commit")
	}
	var actual map[string]json.RawMessage
	if err = json.Unmarshal(saved.items[1], &actual); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actual["note"], wire(newNote)) {
		t.Fatal("current note did not survive")
	}
	for _, key := range []string{"status", "spec", "jobs", "wait_on", "scheduler", "owner_reply_id", "lastJob", "lastjob"} {
		if !bytes.Equal(actual[key], wire(row[key])) {
			t.Errorf("changed untouched field %s", key)
		}
	}
	if cloudSpelling && bytes.Count(actual["original_numbers"], []byte(precise)) != exactCount {
		t.Fatal("normal edit did not preserve the Cloud spellings")
	}
	if !bytes.Equal(saved.items[2], dependency) {
		t.Fatal("changed dependency row")
	}
	var refs []struct {
		File   string
		SHA256 string
	}
	if err = json.Unmarshal(actual["note_history_archives"], &refs); err != nil || len(refs) != 1 {
		t.Fatal("the committed row does not refer to one immutable history segment")
	}
	assetPath := filepath.Join(home, "note-history-v1", refs[0].File)
	alias, err := ledger.ResolveAsset(assetPath)
	if err != nil || alias.SHA256 != refs[0].SHA256 {
		t.Fatal("the remote history segment could not be resolved")
	}
	asset, err := ledger.Asset(refs[0].SHA256)
	if err != nil || digest(asset.Bytes) != refs[0].SHA256 || !bytes.Equal(read(t, assetPath), asset.Bytes) {
		t.Fatal("remote history bytes differ from the published segment")
	}
	var archived struct {
		Entries []json.RawMessage
	}
	if err = json.Unmarshal(asset.Bytes, &archived); err != nil || len(archived.Entries) != 4 {
		t.Fatal("wrong number of archived history entries")
	}
	if !bytes.Contains(archived.Entries[0], []byte("0.10000000000000001")) {
		t.Fatal("archiving changed an untouched number representation")
	}
	expected := append(oldEntries, map[string]any{"note": "before", "updated": "2026-01-01 09:00"})
	for idx, value := range expected {
		var entry any
		decoder := json.NewDecoder(bytes.NewReader(archived.Entries[idx]))
		decoder.UseNumber()
		if err = decoder.Decode(&entry); err != nil || !bytes.Equal(wire(entry), wire(value)) {
			t.Errorf("archived entry %d changed", idx)
		}
	}
}

// A reader keeps its own temporary cache when switching binary pairs.
type historyPair struct{ cli, bridge string }

type historyReader struct {
	home string
	pair historyPair
}

func historyMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newHistoryReader(t *testing.T, c *Client, id string, pair historyPair) *historyReader {
	t.Helper()
	cache := cachePath(t)
	pc := &historyReader{home: filepath.Dir(cache)}
	historyMust(t, SaveConfig(filepath.Join(pc.home, "fixture.dpapi"), Config{
		BaseURL: c.base, SyncToken: c.token, ClientID: id, CachePath: cache,
	}))
	pc.use(t, pair)
	return pc
}

func (pc *historyReader) use(t *testing.T, pair historyPair) {
	t.Helper()
	historyMust(t, atomicWrite(filepath.Join(pc.home, "todo.remote.json"), wire(map[string]string{
		"bridge": pair.bridge, "credentials": filepath.Join(pc.home, "fixture.dpapi"),
	})))
	pc.pair = pair
}

func (pc *historyReader) ok(t *testing.T, args ...string) []byte {
	t.Helper()
	code, out, _ := runRustCLIOutcome(t, pc.pair.cli, pc.home, args...)
	if code != 0 {
		t.Fatalf("%s: unexpected exit %d", args[0], code)
	}
	return out
}

func TestRustCLIReadsAndRestoresHistoryFromAnotherCache(t *testing.T) {
	cli, bridge := os.Getenv("TODO_REMOTE_TEST_CLI"), os.Getenv("TODO_REMOTE_TEST_BRIDGE")
	if cli == "" || bridge == "" {
		t.Skip("fresh CLI and bridge fixture binaries not supplied")
	}
	const originalNumber = "0.100000000000000000000000000000000001"
	ledger, client := newAssetServer(t, store.UpdateRequest{RequestID: "history-computer-seed", Upserts: []json.RawMessage{
		json.RawMessage("{\"id\":1,\"note\":\"current\",\"wait_on\":[2],\"note_history\":[{\"note\":\"from the first PC\",\"number\":" + originalNumber + "}]}"),
		json.RawMessage("{\"id\":2,\"note\":\"prerequisite\"}"),
	}}, nil)
	pair := historyPair{cli, bridge}
	writer := newHistoryReader(t, client, "source-pc", pair)
	writer.ok(t, "archive-history", "1", "--apply")
	before, err := ledger.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	reader := newHistoryReader(t, client, "history-reader", pair)
	reading := reader.ok(t, "history", "1")
	if !bytes.Contains(reading, []byte("from the first PC")) {
		t.Fatal("history entry is missing from a new cache")
	}
	unmodified, err := ledger.Snapshot()
	if err != nil || unmodified.Revision != before.Revision || unmodified.StateID != before.StateID ||
		!bytes.Equal(unmodified.Document, before.Document) {
		t.Fatal("reading an archive changed the Cloud ledger")
	}
	restore := newHistoryReader(t, client, "history-restorer", pair)
	result := restore.ok(t, "restore-history", "1", "--apply")
	if !bytes.Contains(result, []byte("\"saved\":true")) {
		t.Fatal("restore did not report a confirmed save")
	}
	after, err := ledger.Snapshot()
	if err != nil || after.Revision != before.Revision+1 ||
		!bytes.Contains(after.Document, []byte(originalNumber)) ||
		!bytes.Contains(after.Document, []byte("\"wait_on\":[2]")) ||
		bytes.Contains(after.Document, []byte("\"note_history_archives\"")) {
		t.Fatal("cross-PC restore did not preserve the exact history and current dependency")
	}

	// Start a second archival cycle. Another new PC will have no copy of
	// that accepted segment when it makes the next capacity-bound edit.
	writer.ok(t, "archive-history", "1", "--apply")
	current, err := ledger.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	var rows struct {
		Items []json.RawMessage
	}
	if err := json.Unmarshal(current.Document, &rows); err != nil {
		t.Fatal(err)
	}
	row := make(map[string]json.RawMessage)
	if err := json.Unmarshal(rows.Items[0], &row); err != nil {
		t.Fatal(err)
	}
	nextHistory := map[string]any{"note": "second PC history"}
	addHistoryIndentation(t, nextHistory, func() []byte {
		row["note_history"] = wire([]map[string]any{nextHistory})
		return wire(row)
	})
	row["note_history"] = wire([]map[string]any{nextHistory})
	_, err = ledger.Update(store.UpdateRequest{
		RequestID: "new-pc-next-history-fixture", BaseRevision: current.Revision, BaseStateID: current.StateID,
		Upserts: []json.RawMessage{wire(row)},
	})
	if err != nil {
		t.Fatal(err)
	}
	nextPC := newHistoryReader(t, client, "next-pc-edit", pair)
	newNoteFile := filepath.Join(nextPC.home, "note.txt")
	if err := os.WriteFile(newNoteFile, []byte(strings.Repeat("y", 16<<10)), 0600); err != nil {
		t.Fatal(err)
	}
	nextPC.ok(t, "edit", "1", "--note-file", newNoteFile)
	item, err := ledger.Item(1)
	if err != nil {
		t.Fatal(err)
	}
	var latest []json.RawMessage
	if err := json.Unmarshal(item.Item, &row); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(row["note_history_archives"], &latest); err != nil || len(latest) != 2 {
		t.Fatal("normal save in a new cache did not append one archive")
	}
}

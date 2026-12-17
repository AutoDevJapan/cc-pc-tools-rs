//go:build windows

package transport

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"autodevjapan/shared-todo-cloud/internal/store"
)

// These tests use two Windows release pairs against an isolated HTTP store.
// Set TODO_REMOTE_TEST_CLI, TODO_REMOTE_TEST_BRIDGE and their counterparts
// TODO_REMOTE_TEST_PREVIOUS_CLI and TODO_REMOTE_TEST_PREVIOUS_BRIDGE.
// Each simulated PC gets a separate home; no markers are shared across PCs.

func TestHistoryRollback(t *testing.T) {
	pairs := rollbackPairs{
		current:  historyPair{os.Getenv("TODO_REMOTE_TEST_CLI"), os.Getenv("TODO_REMOTE_TEST_BRIDGE")},
		previous: historyPair{os.Getenv("TODO_REMOTE_TEST_PREVIOUS_CLI"), os.Getenv("TODO_REMOTE_TEST_PREVIOUS_BRIDGE")},
	}
	run, err := pairs.ready(*historyRollback)
	if err != nil {
		t.Fatal(err)
	}
	if !run {
		t.Skip("dedicated Windows fixtures only: supply both pairs and pass -args -history-rollback")
	}
	t.Run("PerReader", pairs.perReader)
	t.Run("AfterAnotherWriter", pairs.afterAnotherWriter)
	t.Run("RestoreOnce", pairs.restoreOnce)
	t.Run("WhenRestoreExceedsLimit", pairs.whenRestoreExceedsLimit)
	t.Run("DamagedReplica", pairs.damagedReplica)
	t.Run("RepeatedReference", pairs.repeatedReference)
	t.Run("LostRestoreReceipt", pairs.lostRestoreReceipt)
}

// Partial coverage must not look like success after a rollback. The next
// candidate page completes one reader, preview completes a different reader.
func (pairs rollbackPairs) perReader(t *testing.T) {
	l, want, refs := pairs.seedHistory(t)
	a, b := l.reader(t, "pages"), l.reader(t, "preview")
	other := l.refs(t, 2, 1)[0]
	l.noSave(t, func() {
		a.page(t, 1, 0, 100, want)
		l.traffic.check(t, refs[0].SHA256)
		refs[0].verify(t, l, a)
		refs[1].absent(t, a)
		a.use(t, l.previous)
		a.refuse(t, "os error 2", "history", "1", "--offset", "100", "--limit", "3")
		l.traffic.check(t)
		a.use(t, l.current)
		a.pages(t, 1, want, 100)
		l.traffic.check(t, refs[1].SHA256)
		for _, r := range refs {
			r.verify(t, l, a)
			r.absent(t, b)
		}
		l.traffic.fail(refs[1].SHA256)
		b.refuse(t, "todo_remote_operation_failed", "restore-history", "1")
		l.traffic.check(t, refs[0].SHA256, refs[1].SHA256)
		refs[0].verify(t, l, b)
		refs[1].absent(t, b)
		l.traffic.fail("")
		b.restore(t, 1, false, 102)
		l.traffic.check(t, refs[1].SHA256)
		b.restore(t, 1, false, 102)
		l.traffic.check(t)
		for _, pc := range []*historyReader{a, b} {
			for _, r := range refs {
				r.verify(t, l, pc)
			}
			other.absent(t, pc)
			// Rehearse the complete operator sequence in both warmed homes.
			original := read(t, pc.cache())
			sidecar := read(t, pc.cache()+".remote-revision")
			pc.restore(t, 1, false, 102)
			pc.pages(t, 1, want, 100)
			pc.restore(t, 1, false, 102)
			pc.ok(t, "capacity-status")
			l.synced(t, pc)
			pc.use(t, l.previous)
			pc.pages(t, 1, want, 20)
			pc.refuse(t, "os error 2", "history", "2")
			l.synced(t, pc)
			if !bytes.Equal(read(t, pc.cache()), original) || !bytes.Equal(read(t, pc.cache()+".remote-revision"), sidecar) {
				t.Fatal("rehearsal changed cache bytes or metadata")
			}
		}
		l.traffic.check(t)
		// Reader B also needs item 2. Item 1's successful preview does not
		// cover a second item, even in the same cache and at the same revision.
		b.use(t, l.current)
		for range 2 {
			b.restore(t, 2, false, 1)
		}
		other.verify(t, l, b)
		other.absent(t, a)
		b.use(t, l.previous)
		b.pages(t, 2, []json.RawMessage{wire(map[string]string{"note": "other-row"})}, 20)
		l.traffic.check(t, other.SHA256)
		l.synced(t, b)
	})
	t.Log("two readers verified 103 entries; a partial page missed segment 2; preview retry fetched only segment 2; item 2 separately recovered only on reader B")
}

func (pairs rollbackPairs) afterAnotherWriter(t *testing.T) {
	l, want, oldRefs := pairs.seedHistory(t)
	reader := l.reader(t, "reader")
	l.noSave(t, func() { reader.restore(t, 1, false, 102); l.synced(t, reader) })
	l.traffic.check(t, oldRefs[0].SHA256, oldRefs[1].SHA256)
	// Archiving the inline entry changes the required files, but neither the
	// history count nor the text changes. Do not rely on count alone.
	writer := l.reader(t, "peer")
	before := l.snapshot(t)
	writer.ok(t, "archive-history", "1", "--apply")
	l.traffic.check(t, oldRefs[0].SHA256, oldRefs[1].SHA256)
	refs := l.refs(t, 1, 3)
	after := l.snapshot(t)
	if after.Revision != before.Revision+1 || after.StateID == before.StateID {
		t.Fatal("peer did not advance")
	}
	l.noSave(t, func() {
		cache, side := read(t, reader.cache()), read(t, reader.cache()+".remote-revision")
		reader.refuse(t, "todo_remote_cache_revision_mismatch", "capacity-status")
		if !bytes.Equal(cache, read(t, reader.cache())) || !bytes.Equal(side, read(t, reader.cache()+".remote-revision")) {
			t.Fatal("version probe rewrote stale cache")
		}
		reader.use(t, l.previous)
		reader.refuse(t, "os error 2", "history", "1", "--offset", "102", "--limit", "1")
		l.traffic.check(t)
		reader.use(t, l.current)
		reader.restore(t, 1, false, 103)
		l.traffic.check(t, refs[2].SHA256)
		reader.restore(t, 1, false, 103)
		for _, r := range refs {
			r.verify(t, l, reader)
		}
		reader.ok(t, "capacity-status")
		reader.use(t, l.previous)
		reader.pages(t, 1, want, 100)
		l.synced(t, reader)
		l.traffic.check(t)
	})
	previous := l.fields(t, 1)
	reader.edit(t, "引継ぎ後の追記")
	edited := l.snapshot(t)
	if edited.Revision != after.Revision+1 || edited.StateID == after.StateID {
		t.Fatal("no new revision")
	}
	fields := l.fields(t, 1)
	if !bytes.Equal(fields["note"], wire("引継ぎ後の追記")) {
		t.Fatal("previous release did not save")
	}
	for _, key := range []string{"note_history_archives", "status", "wait_on", "lastJob", "lastjob"} {
		if len(previous[key]) == 0 || !rawEqual(fields[key], previous[key]) {
			t.Fatalf("changed %s", key)
		}
	}
	want = append(want, wire(map[string]json.RawMessage{"note": previous["note"], "updated": previous["updated"]}))
	l.noSave(t, func() {
		reader.edit(t, "引継ぎ後の追記")
		reader.pages(t, 1, want, 100)
		writer.pages(t, 1, want, 20)
		for _, pc := range []*historyReader{reader, writer} {
			l.synced(t, pc)
			for _, r := range refs {
				r.verify(t, l, pc)
			}
		}
		l.traffic.check(t)
	})
	t.Logf("same 103 entries across revisions %d and %d; only third file needed; old edit and retry yielded 104 entries at %d", before.Revision, after.Revision, edited.Revision)
}

func (pairs rollbackPairs) restoreOnce(t *testing.T) {
	l, want, refs := pairs.seedHistory(t)
	reader := l.reader(t, "restore")
	l.noSave(t, func() { reader.restore(t, 1, false, 102); reader.restore(t, 1, false, 102) })
	l.traffic.check(t, refs[0].SHA256, refs[1].SHA256)
	before := l.snapshot(t)
	row := l.fields(t, 1)
	other := l.fields(t, 2)
	reader.restore(t, 1, true, 102)
	after := l.snapshot(t)
	if after.Revision != before.Revision+1 || after.StateID == before.StateID {
		t.Fatal("expected one restore")
	}
	restored := l.fields(t, 1)
	if len(restored["note_history_archives"]) != 0 {
		t.Fatal("restored references remain")
	}
	for k, b := range row {
		if k != "note_history" && k != "note_history_archives" && !rawEqual(b, restored[k]) {
			t.Fatalf("restore changed %s", k)
		}
	}
	sameEntries(t, l.inline(t), want)
	cold := l.reader(t, "previous-release")
	cold.use(t, l.previous)
	l.noSave(t, func() {
		reader.restore(t, 1, true, 0)
		reader.restore(t, 1, false, 0)
		cold.pages(t, 1, want, 100)
		for _, r := range refs {
			r.verify(t, l, reader)
			r.absent(t, cold)
		}
		l.synced(t, cold)
		l.synced(t, reader)
		if !reflect.DeepEqual(other, l.fields(t, 2)) {
			t.Fatal("unrelated item changed")
		}
		l.traffic.check(t)
	})
	t.Logf("102 archived + 1 inline; restore revision %d -> %d; repeat had saved=false, cold previous release read 103 entries", before.Revision, after.Revision)
}

// Preview fetches archives. It is not a guarantee that an inline restore
// fits the PC writer's limit. Drive the real limit with the existing small
// transfer / large indentation fixture, never a lowered test limit.
func (pairs rollbackPairs) whenRestoreExceedsLimit(t *testing.T) {
	first := map[string]any{"note": "行1\r\n行2", "n": int64(9007199254740993)}
	original := []any{first, "同じ", "同じ"}
	row := map[string]any{"id": 1, "project": "demo", "title": "History fixture", "status": "todo", "updated": "2026-01-01 09:00", "note": "旧メモ", "note_history": original}
	addHistoryIndentation(t, first, func() []byte { return wire(row) })
	l := pairs.newLab(t, wire(row))
	w := l.reader(t, "writer")
	var want []json.RawMessage
	historyMust(t, json.Unmarshal(wire(original), &want))
	want = append(want, wire(map[string]any{"note": row["note"], "updated": row["updated"]}))
	w.edit(t, strings.Repeat("x", 16<<10))
	ref := l.refs(t, 1, 1)[0]
	ref.verify(t, l, w)
	// Measure the proposed full restore independently of CLI receipt text.
	state := l.snapshot(t)
	doc, err := parseDocument(state.Document)
	historyMust(t, err)
	inline := l.fields(t, 1)
	inline["note_history"] = wire(want)
	delete(inline, "note_history_archives")
	doc.items[1] = wire(inline)
	proposed, err := doc.bytes()
	historyMust(t, err)
	var pretty bytes.Buffer
	historyMust(t, json.Indent(&pretty, proposed, "", " "))
	if pretty.Len() <= store.MaxDocumentBytes || len(proposed) >= store.MaxDocumentBytes {
		t.Fatal("failed to cross the real pretty limit")
	}
	reader := l.reader(t, "archive-only")
	l.noSave(t, func() {
		reader.restore(t, 1, false, 4)
		l.traffic.check(t, ref.SHA256)
		ref.verify(t, l, reader)
		initial, side := read(t, reader.cache()), read(t, reader.cache()+".remote-revision")
		for range 2 {
			reader.restore(t, 1, false, 4)
			reader.refuse(t, "todo_store_too_large", "restore-history", "1", "--apply")
			ref.verify(t, l, reader)
			l.synced(t, reader)
		}
		reader.use(t, l.previous)
		reader.pages(t, 1, want, 2)
		if !bytes.Equal(initial, read(t, reader.cache())) || !bytes.Equal(side, read(t, reader.cache()+".remote-revision")) {
			t.Fatal("read or rejected restore rewrote cache")
		}
		l.traffic.check(t)
	})
	reader.ok(t, "progress", "1", "37")
	l.synced(t, reader)
	l.noSave(t, func() {
		w.pages(t, 1, want, 2)
		reader.pages(t, 1, want, 2)
		l.synced(t, w)
		l.synced(t, reader)
		if string(l.fields(t, 1)["progress"]) != "37" || l.snapshot(t).Revision != state.Revision+1 {
			t.Fatal("previous release did not save progress once")
		}
		if l.refs(t, 1, 1)[0] != ref {
			t.Fatal("archive link changed")
		}
		ref.verify(t, l, w)
		ref.verify(t, l, reader)
		l.traffic.check(t)
	})
	t.Logf("inline proposal %d bytes pretty, limit %d; two refusals, cached history and progress preserved; revision %d -> %d", pretty.Len(), store.MaxDocumentBytes, state.Revision, l.snapshot(t).Revision)
}

// A damaged local replica must not be mistaken for a missing one. Simulate
// retaining the bad bytes in a separate test folder before a validated retry.
func (pairs rollbackPairs) damagedReplica(t *testing.T) {
	l, want, refs := pairs.seedHistory(t)
	pc := l.reader(t, "reader")
	l.noSave(t, func() {
		pc.restore(t, 1, false, 102)
		l.traffic.check(t, refs[0].SHA256, refs[1].SHA256)
		target := refs[1].path(pc)
		broken := read(t, target)
		pos := bytes.Index(broken, []byte("09:00"))
		if pos < 0 {
			t.Fatal("expected fixture timestamp")
		}
		broken[pos] = '1'
		historyMust(t, os.WriteFile(target, broken, 0600))
		for range 2 {
			pc.refuse(t, "archive bytes differ", "restore-history", "1")
			if !bytes.Equal(broken, read(t, target)) {
				t.Fatal("damaged file overwritten")
			}
			refs[0].verify(t, l, pc)
			l.synced(t, pc)
		}
		l.traffic.check(t)
		retained := filepath.Join(t.TempDir(), refs[1].File)
		historyMust(t, os.Rename(target, retained))
		pc.restore(t, 1, false, 102)
		l.traffic.check(t, refs[1].SHA256)
		for _, r := range refs {
			r.verify(t, l, pc)
		}
		if !bytes.Equal(broken, read(t, retained)) {
			t.Fatal("damaged bytes not retained")
		}
		pc.use(t, l.previous)
		pc.pages(t, 1, want, 100)
		l.traffic.check(t)
		l.synced(t, pc)
	})
	t.Log("equal-length local corruption detected twice, no overwrite; retained bad bytes, fetched only missing segment, verified previous reader")
}

// A ledger may reference the same immutable segment twice. Deduplicate
// transfers, never the logical sequence of entries.
func (pairs rollbackPairs) repeatedReference(t *testing.T) {
	l, want, refs := pairs.seedHistory(t)
	state := l.snapshot(t)
	item := l.fields(t, 1)
	var raw []json.RawMessage
	historyMust(t, json.Unmarshal(item["note_history_archives"], &raw))
	item["note_history_archives"] = wire([]json.RawMessage{raw[0], raw[1], raw[0]})
	_, err := l.db.UpdateWithHistory(store.UpdateRequest{RequestID: "repeat-reference", BaseRevision: state.Revision, BaseStateID: state.StateID, Upserts: []json.RawMessage{wire(item)}})
	historyMust(t, err)
	if l.refs(t, 1, 3)[2] != refs[0] {
		t.Fatal("fixture did not repeat first reference")
	}
	tail := want[len(want)-1]
	want = append(want[:len(want)-1], want[:refs[0].Entries]...)
	want = append(want, tail)
	reader := l.reader(t, "duplicate-reader")
	l.noSave(t, func() {
		reader.restore(t, 1, false, len(want)-1)
		l.traffic.check(t, refs[0].SHA256, refs[1].SHA256)
		reader.restore(t, 1, false, len(want)-1)
		reader.use(t, l.previous)
		reader.pages(t, 1, want, 100)
		l.traffic.check(t)
		l.synced(t, reader)
	})
	reader.use(t, l.current)
	before := l.snapshot(t)
	reader.restore(t, 1, true, len(want)-1)
	if l.snapshot(t).Revision != before.Revision+1 {
		t.Fatal("restore was not a single change")
	}
	l.noSave(t, func() {
		reader.restore(t, 1, true, 0)
		sameEntries(t, l.inline(t), want)
		l.traffic.check(t)
		l.synced(t, reader)
	})
	t.Logf("three references, two distinct files fetched, %d logical entries in order", len(want))
}

// Force the normal --apply to succeed on the server, then hide its response
// and receipts. The reader must reconcile before it can proceed.
func (pairs rollbackPairs) lostRestoreReceipt(t *testing.T) {
	l, want, refs := pairs.seedHistory(t)
	pc := l.reader(t, "interrupted")
	pc.restore(t, 1, false, 102)
	l.traffic.check(t, refs[0].SHA256, refs[1].SHA256)
	before := l.snapshot(t)
	l.traffic.dropReply(true)
	code, out, stderr := runRustCLIOutcome(t, pc.pair.cli, pc.home, "restore-history", "1", "--apply")
	_, outcomeErr := requireHistoryFields(stderr, map[string]any{"error": "todo_remote_commit_unconfirmed"})
	if code != 76 || len(out) != 0 || outcomeErr != nil {
		t.Fatal("unconfirmed restore reported a definite outcome")
	}
	pending, err := readPending(pc.cache())
	historyMust(t, err)
	if pending == nil || pending.BaseRevision != before.Revision || pending.BaseStateID != before.StateID {
		t.Fatal("missing restore journal")
	}
	after := l.snapshot(t)
	if after.Revision != before.Revision+1 {
		t.Fatal("expected one accepted operation")
	}
	sameEntries(t, l.inline(t), want)
	l.noSave(t, func() {
		pc.refuse(t, "todo_remote_cache_revision_mismatch", "capacity-status")
		l.traffic.dropReply(false)
		pc.ok(t, "list", "demo")
		l.synced(t, pc)
		pending, err = readPending(pc.cache())
		historyMust(t, err)
		if pending != nil {
			t.Fatal("receipt not resolved")
		}
		pc.restore(t, 1, true, 0)
		pc.use(t, l.previous)
		pc.pages(t, 1, want, 100)
		l.synced(t, pc)
		l.traffic.check(t)
	})
	t.Logf("lost restore receipt: exit 76, same-home reconciliation, no extra write or download, revision %d -> %d", before.Revision, after.Revision)
}

package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"
)

// Put nearly all of the size in indentation, keeping this fixture small
// enough to exercise the real cap under the race detector.
func browserArchivePadding(t *testing.T, edited json.RawMessage, histories ...json.RawMessage) json.RawMessage {
	t.Helper()
	const depth = 112
	elements := (MaxDocumentBytes - (64 << 10)) / (depth + 6)
	fields := map[string]json.RawMessage{
		"id": json.RawMessage(strconv.Itoa(len(histories) + 2)), "padding": json.RawMessage(`""`),
		"nested": json.RawMessage(strings.Repeat("[", depth) + strings.Repeat("0,", elements-1) + "0" + strings.Repeat("]", depth)),
	}
	ledger := map[string]json.RawMessage{
		"next_id": json.RawMessage(strconv.Itoa(len(histories) + 3)),
		"items":   encodeArray(append(append([]json.RawMessage{edited}, histories...), encodeObject(fields))),
	}
	size, err := measureJSON(encodeObject(ledger), 0)
	if err != nil || size.Pretty >= MaxDocumentBytes {
		t.Fatalf("invalid padding fixture size: %+v, %v", size, err)
	}
	fields["padding"], err = json.Marshal(strings.Repeat("x", MaxDocumentBytes+1-int(size.Pretty)))
	if err != nil {
		t.Fatal(err)
	}
	return encodeObject(fields)
}

func TestBrowserArchiveFitsWhenPrettyShrinksAndCompactGrows(t *testing.T) {
	s, _ := stateFixture(t)
	beforeEdit := json.RawMessage(`{"id":1,"title":"task","status":"todo","note":"keep"}`)
	edit := json.RawMessage(`{"id":1,"title":"tasks","status":"todo","note":"keep"}`)
	history := json.RawMessage(`{"id":2,"note":"retained","note_history":[{"note":"note 001","updated":"2026-12-14"},{"note":"note 002","updated":"2026-12-14"},{"note":"note 003","updated":"2026-12-14"},{"note":"note 004","updated":"2026-12-14"},{"note":"note 005","updated":"2026-12-14"}],"title":"todo"}`)
	padding := browserArchivePadding(t, edit, history)
	seed, err := s.Update(UpdateRequest{RequestID: "pretty-seed", Upserts: []json.RawMessage{beforeEdit, history, padding}})
	if err != nil {
		t.Fatal(err)
	}
	request := UpdateRequest{RequestID: "pretty-archive", BaseRevision: seed.Revision, BaseStateID: seed.StateID, Upserts: []json.RawMessage{edit}}
	prospective := encodeObject(map[string]json.RawMessage{"next_id": json.RawMessage(`4`), "items": encodeArray([]json.RawMessage{edit, history, padding})})
	beforeSize, err := measureJSON(prospective, 0)
	if err != nil || beforeSize.Pretty != MaxDocumentBytes+1 || beforeSize.Compact >= MaxDocumentBytes {
		t.Fatalf("expected pretty-only overflow by one byte: %+v, %v", beforeSize, err)
	}
	receipt, err := s.UpdateWithHistory(request)
	if err != nil {
		t.Fatalf("browser save rejected %d-byte pretty document despite archivable history: %v", beforeSize.Pretty, err)
	}
	if receipt.Revision != seed.Revision+1 || receipt.Upserts != 2 {
		t.Fatalf("archive and edit must share one revision: %+v", receipt)
	}
	edited, err := s.Item(1)
	if err != nil || edited.Revision != receipt.Revision || !bytes.Equal(edited.Item, edit) {
		t.Fatalf("edited row did not commit with the archive: revision %d, %v", edited.Revision, err)
	}
	stored, err := s.Item(2)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 273 || len(stored.Item) != 315 {
		t.Fatalf("expected compact row to grow from 273 to 315 bytes, got %d to %d", len(history), len(stored.Item))
	}
	row, err := object(stored.Item)
	if err != nil {
		t.Fatal(err)
	}
	var refs []struct{ SHA256 string }
	if json.Unmarshal(row["note_history_archives"], &refs) != nil || len(refs) != 1 || string(row["note_history"]) != "[]" || string(row["note"]) != `"retained"` {
		t.Fatal("expected one archive and retained current note")
	}
	asset, err := s.Asset(refs[0].SHA256)
	previous, priorErr := object(history)
	var archived struct{ Entries json.RawMessage }
	if err != nil || priorErr != nil || digest(asset.Bytes) != refs[0].SHA256 || json.Unmarshal(asset.Bytes, &archived) != nil || !bytes.Equal(archived.Entries, previous["note_history"]) {
		t.Fatal("archive did not retain all five original entries")
	}
	after, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	afterSize, err := measureJSON(after.Document, 0)
	if err != nil || afterSize.Pretty != MaxDocumentBytes-20 {
		t.Fatalf("pretty size after archive: %+v, %v", afterSize, err)
	}
	t.Logf("pretty document: %d -> %d bytes; compact history row: %d -> %d bytes", beforeSize.Pretty, afterSize.Pretty, len(history), len(stored.Item))
}

func TestBrowserArchiveRejectsConflictingDuplicateReferences(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		value       json.RawMessage
	}{
		{"different item", "todo_id", json.RawMessage(`3`)},
		{"different count", "entries", json.RawMessage(`2`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := stateFixture(t)
			beforeEdit := json.RawMessage(`{"id":1,"title":"task","status":"todo","note":"keep"}`)
			edit := json.RawMessage(`{"id":1,"title":"tasks","status":"todo","note":"keep"}`)
			old := json.RawMessage(`{"domain":"cc-todo-note-history-v1","todo_id":2,"entries":["saved old note"]}`)
			sha := digest(old)
			file := "2-" + sha + ".json"
			if _, err := s.PutAsset(Asset{SHA256: sha, OriginalPath: "note-history-v1/" + file, Kind: "note-history", Bytes: old}); err != nil {
				t.Fatal(err)
			}
			good, err := json.Marshal(map[string]any{"domain": "cc-todo-note-history-v1", "todo_id": 2, "file": file, "sha256": sha, "bytes": len(old), "entries": 1})
			if err != nil {
				t.Fatal(err)
			}
			bad, err := object(good)
			if err != nil {
				t.Fatal(err)
			}
			bad[tc.field] = tc.value
			inline := json.RawMessage(`["` + strings.Repeat("h", 1024) + `"]`)
			history := encodeObject(map[string]json.RawMessage{"id": json.RawMessage(`2`), "note": json.RawMessage(`"keep"`), "note_history": inline, "note_history_archives": encodeArray([]json.RawMessage{good, encodeObject(bad)})})
			padding := browserArchivePadding(t, edit, history)
			if _, err := s.Update(UpdateRequest{RequestID: "conflicting-history-seed", Upserts: []json.RawMessage{beforeEdit, history, padding}}); err != nil {
				t.Fatal(err)
			}
			before, err := s.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			request := UpdateRequest{RequestID: "conflicting-history-edit", BaseRevision: before.Revision, BaseStateID: before.StateID, Upserts: []json.RawMessage{edit}}
			receipt, err := s.UpdateWithHistory(request)
			var failure *Error
			if !errors.As(err, &failure) || failure.Reason != "invalid_history_archive" {
				t.Fatalf("expected an invalid history reference before commit, got revision %d: %v", receipt.Revision, err)
			}
			after, err := s.Snapshot()
			if err != nil || after.Revision != before.Revision || after.StateID != before.StateID || !bytes.Equal(after.Document, before.Document) {
				t.Fatal("rejected update changed the synthetic ledger")
			}
			asset, err := s.Asset(sha)
			if err != nil || !bytes.Equal(asset.Bytes, old) {
				t.Fatal("rejected update changed the prior archive")
			}
			if _, err := s.Operation(request.RequestID); !errors.Is(err, ErrNotFound) {
				t.Fatal("rejected update left an operation receipt")
			}
			segment := json.RawMessage(`{"domain":"cc-todo-note-history-v1","entries":` + string(inline) + `,"todo_id":2}`)
			if _, err := s.Asset(digest(segment)); !errors.Is(err, ErrNotFound) {
				t.Fatal("rejected update published a new archive")
			}
		})
	}
}

func TestBrowserArchiveSkipsRawSavingsThatWorsenPrettyOverflow(t *testing.T) {
	s, _ := stateFixture(t)
	beforeEdit := json.RawMessage(`{"id":1,"title":"task","status":"todo","note":"keep"}`)
	edit := json.RawMessage(`{"id":1,"title":"tasks","status":"todo","note":"keep"}`)
	short := json.RawMessage(`{"id":2,"note":"retained","note_history":[{"note":"note 001","updated":"2026-12-14"},{"note":"note 002","updated":"2026-12-14"},{"note":"note 003","updated":"2026-12-14"},{"note":"note 004","updated":"2026-12-14"},{"note":"note 005","updated":"2026-12-14"}],"title":"todo"}`)
	long := json.RawMessage(`{"id":3,"note":"untouched","note_history":["` + strings.Repeat("x", 255) + `"],"title":"large-compact-history","wait_on":[2]}`)
	padding := browserArchivePadding(t, edit, short, long)

	// Build the two would-be rows independently of the archive planner.
	shorter, shortSHA := archivedBrowserFixture(t, short)
	larger, longSHA := archivedBrowserFixture(t, long)
	pretty := func(row2, row3 json.RawMessage) documentSize {
		t.Helper()
		doc := encodeObject(map[string]json.RawMessage{
			"next_id": json.RawMessage("5"), "items": encodeArray([]json.RawMessage{edit, row2, row3, padding}),
		})
		size, err := measureJSON(doc, 0)
		if err != nil {
			t.Fatal(err)
		}
		return size
	}
	before := pretty(short, long)
	shortOnly := pretty(shorter, long)
	both := pretty(shorter, larger)
	if before.Pretty != 67108865 || shortOnly.Pretty != 67108844 || both.Pretty != 67108895 ||
		before.Raw >= MaxDocumentBytes || before.Compact >= MaxDocumentBytes || len(larger) >= len(long) {
		t.Fatalf("fixture sizes differ: before=%+v short=%+v both=%+v", before, shortOnly, both)
	}
	seed, err := s.Update(UpdateRequest{RequestID: "pretty-mixed-seed", Upserts: []json.RawMessage{beforeEdit, short, long, padding}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.UpdateWithHistory(UpdateRequest{RequestID: "pretty-mixed-edit", BaseRevision: seed.Revision, BaseStateID: seed.StateID, Upserts: []json.RawMessage{edit}})
	if err != nil || got.Revision != seed.Revision+1 || got.Upserts != 2 {
		t.Fatalf("expected edit and one useful archive at %d bytes; got revision %d with %d upserts: %v", shortOnly.Pretty, got.Revision, got.Upserts, err)
	}
	for index, want := range []json.RawMessage{edit, shorter, long, padding} {
		item, err := s.Item(int64(index + 1))
		if err != nil || !bytes.Equal(item.Item, want) {
			t.Fatalf("unexpected bytes for row %d: %v", index+1, err)
		}
	}
	if asset, err := s.Asset(shortSHA); err != nil || digest(asset.Bytes) != shortSHA {
		t.Fatalf("valid archive not in same transaction: %v", err)
	}
	if _, err := s.Asset(longSHA); !errors.Is(err, ErrNotFound) {
		t.Fatal("an archive that worsens the active limit was published")
	}
	t.Logf("PC-size %d; only short %d; both %d; committed revision %d", before.Pretty, shortOnly.Pretty, both.Pretty, got.Revision)
}

func archivedBrowserFixture(t *testing.T, original json.RawMessage) (json.RawMessage, string) {
	t.Helper()
	fields, id, err := itemFields(original)
	if err != nil {
		t.Fatal(err)
	}
	entries := fields["note_history"]
	var list []json.RawMessage
	if err := json.Unmarshal(entries, &list); err != nil {
		t.Fatal(err)
	}
	segment, err := json.Marshal(struct {
		Domain  string          `json:"domain"`
		Entries json.RawMessage `json:"entries"`
		ItemID  int64           `json:"todo_id"`
	}{"cc-todo-note-history-v1", entries, id})
	if err != nil {
		t.Fatal(err)
	}
	sha := digest(segment)
	reference, err := json.Marshal(map[string]any{
		"domain": "cc-todo-note-history-v1", "todo_id": id, "bytes": len(segment),
		"entries": len(list), "sha256": sha, "file": strconv.FormatInt(id, 10) + "-" + sha + ".json",
	})
	if err != nil {
		t.Fatal(err)
	}
	fields["note_history"] = json.RawMessage("[]")
	fields["note_history_archives"] = encodeArray([]json.RawMessage{reference})
	return encodeObject(fields), sha
}

func TestBrowserArchiveCombinesComplementarySizeChanges(t *testing.T) {
	s, _ := stateFixture(t)
	beforeEdit := json.RawMessage(`{"id":1,"title":"task"}`)
	edit := json.RawMessage(`{"id":1,"title":"tasks"}`)
	// A removes 92 raw spaces and shrinks compact JSON by 32 bytes, but
	// formatting its archive reference adds 20 bytes to the pretty form.
	a := json.RawMessage(`{"id":2` + strings.Repeat(" ", 92) + `,"note_history":["` + strings.Repeat("x", 286) + `"]}`)
	b := json.RawMessage(`{"id":3,"note_history":[{"note":"note 001","updated":"2026-12-14"},{"note":"note 002","updated":"2026-12-14"},{"note":"note 003","updated":"2026-12-14"},{"note":"note 004","updated":"2026-12-14"},{"note":"note 005","updated":"2026-12-14"}]}`)
	archivedA, digestA := archivedBrowserFixture(t, a)
	archivedB, digestB := archivedBrowserFixture(t, b)
	// An untouched ToDo already has an immutable asset and a small inline
	// entry. Neither the existing asset nor that inline entry should move.
	c := json.RawMessage(`{"id":4,"note_history":["old asset"],"note":"unchanged"}`)
	archivedC, digestC := archivedBrowserFixture(t, c)
	segmentC := []byte(`{"domain":"cc-todo-note-history-v1","entries":["old asset"],"todo_id":4}`)
	if _, err := s.PutAsset(Asset{SHA256: digestC, OriginalPath: "note-history-v1/4-" + digestC + ".json", Kind: "note-history", Bytes: segmentC}); err != nil {
		t.Fatal(err)
	}
	cFields, err := object(archivedC)
	if err != nil {
		t.Fatal(err)
	}
	cFields["note_history"] = json.RawMessage(`["stay inline"]`)
	c = encodeObject(cFields)
	rejectedDigest := digest([]byte(`{"domain":"cc-todo-note-history-v1","entries":["stay inline"],"todo_id":4}`))

	meta := json.RawMessage(`{"next_id":6}`)
	const depth = 112
	elements := (MaxDocumentBytes - (64 << 10)) / (depth + 6)
	filler := map[string]json.RawMessage{
		"id": json.RawMessage("5"), "padding": json.RawMessage(`""`),
		"nested": json.RawMessage(strings.Repeat("[", depth) + strings.Repeat("0,", elements-1) + "0" + strings.Repeat("]", depth)),
	}
	sizeOf := func(rows ...json.RawMessage) documentSize {
		t.Helper()
		var total documentSize
		for _, row := range rows {
			size, err := measureJSON(row, 2)
			if err != nil {
				t.Fatal(err)
			}
			total, err = sumSize(total, size)
			if err != nil {
				t.Fatal(err)
			}
		}
		size, err := documentSizeWithTotals(meta, total)
		if err != nil {
			t.Fatal(err)
		}
		return size
	}
	initial := sizeOf(edit, a, b, c, encodeObject(filler))
	if initial.Pretty >= MaxDocumentBytes-2 {
		t.Fatalf("oversized fixture skeleton: %d", initial.Pretty)
	}
	filler["padding"], err = json.Marshal(strings.Repeat("z", MaxDocumentBytes-2-int(initial.Pretty)))
	if err != nil {
		t.Fatal(err)
	}
	smallFiller := encodeObject(filler)
	afterText := sizeOf(edit, a, b, c, smallFiller)
	if afterText.Raw >= MaxDocumentBytes {
		t.Fatalf("fixture did not leave room for raw whitespace: %d", afterText.Raw)
	}
	rawSpaces := MaxDocumentBytes + 1 - int(afterText.Raw)
	padding := json.RawMessage(string(smallFiller[:len(smallFiller)-1]) + strings.Repeat(" ", rawSpaces) + "}")
	paddingSize, err := measureJSON(padding, 2)
	if err != nil {
		t.Fatal(err)
	}
	check := func(rowA, rowB json.RawMessage, wantRaw, wantPretty uint64) {
		t.Helper()
		small := sizeOf(edit, rowA, rowB, c)
		// Add the fifth item's indentation and separators with its cached size.
		got := documentSize{
			Raw: small.Raw + paddingSize.Raw + 1, Compact: small.Compact + paddingSize.Compact + 1,
			Pretty: small.Pretty + paddingSize.Pretty + 4,
		}
		if got.Raw != wantRaw || got.Pretty != wantPretty || got.Compact > MaxDocumentBytes {
			t.Fatalf("fixture sizes: raw=%d compact=%d pretty=%d; want raw=%d pretty=%d", got.Raw, got.Compact, got.Pretty, wantRaw, wantPretty)
		}
		t.Logf("projected raw=%d compact=%d pretty=%d", got.Raw, got.Compact, got.Pretty)
	}
	check(a, b, 67108865, 67108862)
	check(archivedA, b, 67108741, 67108882)
	check(a, archivedB, 67108907, 67108841)
	check(archivedA, archivedB, 67108783, 67108861)

	seed, err := s.Update(UpdateRequest{RequestID: "pair-seed", Upserts: []json.RawMessage{beforeEdit, a, b, c, padding}})
	if err != nil {
		t.Fatal(err)
	}
	assertRows := func(revision uint64, state string, rows ...json.RawMessage) {
		t.Helper()
		gotRev, gotState, err := s.Version()
		if err != nil || gotRev != revision || gotState != state {
			t.Fatalf("unexpected ledger generation: %d %q: %v", gotRev, gotState, err)
		}
		for i, row := range rows {
			actual, err := s.Item(int64(i + 1))
			if err != nil || !bytes.Equal(actual.Item, row) {
				t.Fatalf("row %d changed unexpectedly: %v", i+1, err)
			}
		}
	}
	assertAbsent := func(digests ...string) {
		t.Helper()
		for _, digest := range digests {
			if _, err := s.Asset(digest); !errors.Is(err, ErrNotFound) {
				t.Fatalf("unselected archive was written: %v", err)
			}
		}
	}
	assertPriorAsset := func() {
		t.Helper()
		got, err := s.Asset(digestC)
		if err != nil || !bytes.Equal(got.Bytes, segmentC) {
			t.Fatalf("prior asset changed: %v", err)
		}
	}
	req := UpdateRequest{RequestID: "pair-cannot-fit", BaseRevision: seed.Revision, BaseStateID: seed.StateID,
		Upserts: []json.RawMessage{json.RawMessage(`{"id":1,"title":"task still exceeding the pretty limit"}`)}}
	if _, err := s.UpdateWithHistory(req); !errors.Is(err, ErrDocumentTooLarge) {
		t.Fatalf("impossible pair must return the size limit: %v", err)
	}
	assertRows(seed.Revision, seed.StateID, beforeEdit, a, b, c, padding)
	assertPriorAsset()
	assertAbsent(digestA, digestB, rejectedDigest)
	if _, err := s.Operation(req.RequestID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rejected save wrote an operation receipt: %v", err)
	}

	req.RequestID = "pair-can-fit"
	req.Upserts = []json.RawMessage{edit}
	got, err := s.UpdateWithHistory(req)
	if err != nil || got.Revision != seed.Revision+1 || got.Upserts != 3 {
		t.Fatalf("expected one revision for the edit plus both archives: %+v, %v", got, err)
	}
	assertRows(got.Revision, got.StateID, edit, archivedA, archivedB, c, padding)
	assertPriorAsset()
	assertAbsent(rejectedDigest)
	for _, sha := range []string{digestA, digestB} {
		asset, err := s.Asset(sha)
		if err != nil || digest(asset.Bytes) != sha {
			t.Fatalf("selected asset not committed: %v", err)
		}
	}
	receipt, err := s.Operation(req.RequestID)
	if err != nil || receipt.Revision != got.Revision || receipt.StateID != got.StateID {
		t.Fatalf("commit receipt differs: %+v, %v", receipt, err)
	}
	if err := s.view(func(tx *bolt.Tx) error {
		size, err := candidateDocumentSize(tx, nil, nil, tx.Bucket(bControl).Get(kMeta))
		if err == nil && (size.Raw != 67108783 || size.Pretty != 67108861 || !size.fits()) {
			t.Fatalf("persisted pair does not match the trial: %+v", size)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("one revision: %d -> %d; upserts=%d", seed.Revision, got.Revision, got.Upserts)
}

func TestBrowserArchivePrefersOneCompleteReduction(t *testing.T) {
	s, _ := stateFixture(t)
	before := json.RawMessage(`{"id":1,"title":"task"}`)
	edit := json.RawMessage(`{"id":1,"title":"task` + strings.Repeat("z", 100) + `"}`)
	partial := json.RawMessage(`{"id":2,"note_history":["` + strings.Repeat("x", 345) + `"]}`)
	entries := make([]json.RawMessage, 15)
	for i := range entries {
		entries[i] = json.RawMessage(`{"note":"b"}`)
	}
	complete := json.RawMessage(`{"id":3,"note_history":` + string(encodeArray(entries)) + `}`)
	_, partialDigest := archivedBrowserFixture(t, partial)
	final, completeDigest := archivedBrowserFixture(t, complete)

	fields, err := object(browserArchivePadding(t, before, partial, complete))
	if err != nil {
		t.Fatal(err)
	}
	var blank string
	if err := json.Unmarshal(fields["padding"], &blank); err != nil || len(blank) == 0 {
		t.Fatalf("invalid fixture padding: %v", err)
	}
	fields["padding"], err = json.Marshal(blank[1:])
	if err != nil {
		t.Fatal(err)
	}
	seed, err := s.Update(UpdateRequest{RequestID: "prefer-one-seed", Upserts: []json.RawMessage{
		before, partial, complete, encodeObject(fields),
	}})
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.UpdateWithHistory(UpdateRequest{RequestID: "prefer-one", BaseRevision: seed.Revision, BaseStateID: seed.StateID, Upserts: []json.RawMessage{edit}})
	if err != nil || v.Revision != seed.Revision+1 || v.Upserts != 2 {
		t.Fatalf("earlier partial relief should not be archived: %+v, %v", v, err)
	}
	for id, want := range map[int64]json.RawMessage{1: edit, 2: partial, 3: final} {
		row, err := s.Item(id)
		if err != nil || !bytes.Equal(row.Item, want) {
			t.Fatalf("unexpected row %d: %v", id, err)
		}
	}
	if _, err := s.Asset(partialDigest); !errors.Is(err, ErrNotFound) {
		t.Fatalf("partial archive was materialized: %v", err)
	}
	if _, err := s.Asset(completeDigest); err != nil {
		t.Fatalf("complete archive missing: %v", err)
	}
}

func TestFittingBrowserArchivePairMatchesExhaustiveSearch(t *testing.T) {
	tests := [][][2]int64{
		{{-124, 20}, {42, -21}, {8, -4}, {-2, 9}},
		{{-6, -8}, {-2, -1}},
		{{-20, 40}, {-10, 40}, {8, -50}, {22, -70}, {9, -31}},
		{{-10, 0}, {-10, 0}, {-15, 0}, {10, -1}, {-15, 10}},
	}
	for _, changes := range tests {
		archives := make([]browserArchiveOption, len(changes))
		for i, change := range changes {
			archives[i] = browserArchiveOption{
				original: rawItem{id: int64(i + 1)},
				archiveSizeChange: archiveSizeChange{
					before: documentSize{Count: 1, Raw: 200, Compact: 20, Pretty: 200},
					after:  documentSize{Count: 1, Raw: uint64(200 + change[0]), Compact: 20, Pretty: uint64(200 + change[1])},
				},
			}
		}
		for raw := int64(-25); raw <= 25; raw++ {
			for pretty := int64(-25); pretty <= 25; pretty++ {
				size := documentSize{Count: uint64(len(archives)), Raw: uint64(MaxDocumentBytes + raw), Compact: MaxDocumentBytes - 1000, Pretty: uint64(MaxDocumentBytes + pretty)}
				want := false
				for i, first := range changes {
					for _, second := range changes[i+1:] {
						want = want || (raw+first[0]+second[0] <= 0 && pretty+first[1]+second[1] <= 0)
					}
				}
				got, err := fittingBrowserArchivePair(size, archives)
				if err != nil || (len(got) != 0) != want {
					t.Fatalf("pair search mismatch for %v at offsets (%d, %d): %v", changes, raw, pretty, err)
				}
				if len(got) != 0 {
					if len(got) != 2 || got[0].original.id == got[1].original.id {
						t.Fatal("pair repeated one ToDo")
					}
					a, b := changes[got[0].original.id-1], changes[got[1].original.id-1]
					if raw+a[0]+b[0] > 0 || pretty+a[1]+b[1] > 0 {
						t.Fatal("returned pair exceeds the cap")
					}
				}
			}
		}
	}
}

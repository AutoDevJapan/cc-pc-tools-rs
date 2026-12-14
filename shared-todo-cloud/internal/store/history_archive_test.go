package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// Put nearly all of the size in indentation, keeping this fixture small
// enough to exercise the real cap under the race detector.
func browserArchivePadding(t *testing.T, edited, history json.RawMessage) json.RawMessage {
	t.Helper()
	const depth = 112
	elements := (MaxDocumentBytes - (64 << 10)) / (depth + 6)
	fields := map[string]json.RawMessage{
		"id": json.RawMessage(`3`), "padding": json.RawMessage(`""`),
		"nested": json.RawMessage(strings.Repeat("[", depth) + strings.Repeat("0,", elements-1) + "0" + strings.Repeat("]", depth)),
	}
	ledger := map[string]json.RawMessage{
		"next_id": json.RawMessage(`4`),
		"items":   encodeArray([]json.RawMessage{edited, history, encodeObject(fields)}),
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

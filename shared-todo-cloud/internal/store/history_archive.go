package store

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strconv"

	"autodevjapan/shared-todo-cloud/internal/assetio"
	bolt "go.etcd.io/bbolt"
)

type historyCandidate struct {
	item rawItem
	size int
}

// compactBrowserUpdate prepares the edit in the existing Cloud transaction.
// Its blobs, references and receipt either commit together or all roll back.
func compactBrowserUpdate(tx *bolt.Tx, items []rawItem, deletes []int64, meta []byte) ([]rawItem, error) {
	if err := checkCandidateSize(tx, items, deletes, meta); !errors.Is(err, ErrDocumentTooLarge) {
		return items, err
	}
	planned := make(map[int64]int, len(items))
	skip := make(map[int64]bool, len(items)+len(deletes))
	var candidates []historyCandidate
	consider := func(item rawItem) {
		if history := item.fields["note_history"]; len(history) > 2 {
			candidates = append(candidates, historyCandidate{item: item, size: len(history)})
		}
	}
	for i, item := range items {
		planned[item.id] = i
		skip[item.id] = true
		consider(item)
	}
	for _, id := range deletes {
		skip[id] = true
	}
	if err := tx.Bucket(bItems).ForEach(func(k, value []byte) error {
		if len(k) != 8 {
			return invalid("invalid_item_id")
		}
		if skip[int64(binary.BigEndian.Uint64(k))] {
			return nil
		}
		fields, id, err := itemFields(value)
		if err != nil {
			return err
		}
		// Retain only the size and bbolt's immutable row until that item is
		// selected. Other items are never re-encoded or written.
		if history := fields["note_history"]; len(history) > 2 {
			candidates = append(candidates, historyCandidate{
				item: rawItem{id: id, raw: value}, size: len(history),
			})
		}
		return nil
	}); err != nil {
		return nil, err
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].size > candidates[j].size })
	for _, candidate := range candidates {
		item, archived, err := archiveBrowserItem(tx, candidate.item)
		if err != nil {
			return nil, err
		}
		if !archived {
			continue
		}
		if i, ok := planned[item.id]; ok {
			items[i] = item
		} else {
			items = append(items, item)
		}
		if err := checkCandidateSize(tx, items, deletes, meta); !errors.Is(err, ErrDocumentTooLarge) {
			return items, err
		}
	}
	return nil, ErrDocumentTooLarge
}

func archiveBrowserItem(tx *bolt.Tx, item rawItem) (rawItem, bool, error) {
	// Use the prospective row so an edit's prior current note is included.
	fields, _, err := itemFields(item.raw)
	if err != nil {
		return rawItem{}, false, err
	}
	var entries, refs []json.RawMessage
	if json.Unmarshal(fields["note_history"], &entries) != nil || entries == nil {
		return rawItem{}, false, invalid("invalid_note_history")
	}
	if len(entries) == 0 {
		return item, false, nil
	}
	if raw, ok := fields["note_history_archives"]; ok &&
		(json.Unmarshal(raw, &refs) != nil || refs == nil) {
		return rawItem{}, false, invalid("invalid_history_archive")
	}
	if err := assetio.VerifyHistoryReferences(item.id, refs, func(sha string) ([]byte, error) {
		asset := tx.Bucket(bBlobs).Get([]byte(sha))
		if asset == nil {
			return nil, invalid("history_asset_missing")
		}
		return asset, nil
	}); err != nil {
		return rawItem{}, false, invalid("invalid_history_archive")
	}

	id := strconv.FormatInt(item.id, 10)
	quotedDomain, _ := json.Marshal(assetio.HistoryDomain)
	segment := encodeObject(map[string]json.RawMessage{
		"domain": quotedDomain, "todo_id": json.RawMessage(id), "entries": encodeArray(entries),
	})
	if len(segment) > MaxDocumentBytes {
		return item, false, nil
	}
	sha := sha256.Sum256(segment)
	sum := hex.EncodeToString(sha[:])
	file := id + "-" + sum + ".json"
	reference, err := json.Marshal(map[string]any{
		"domain": assetio.HistoryDomain, "todo_id": item.id, "file": file, "sha256": sum,
		"bytes": len(segment), "entries": len(entries),
	})
	if err != nil {
		return rawItem{}, false, err
	}
	fields["note_history_archives"] = encodeArray(append(refs, reference))
	fields["note_history"] = json.RawMessage("[]")
	compacted := encodeObject(fields)
	// A compact row can grow even when the one-space PC form shrinks.
	// A raw reduction already helps one of the enforced limits. Otherwise
	// check both formatted sizes with the same counter used at commit.
	if len(compacted) >= len(item.raw) {
		before, err := measureJSON(item.raw, 2)
		if err != nil {
			return rawItem{}, false, err
		}
		after, err := measureJSON(compacted, 2)
		if err != nil {
			return rawItem{}, false, err
		}
		if after.Compact >= before.Compact && after.Pretty >= before.Pretty {
			return item, false, nil
		}
	}
	_, err = putAsset(tx, Asset{
		SHA256: sum, OriginalPath: "note-history-v1/" + file, Kind: "note-history", Bytes: segment,
	})
	if err != nil {
		return rawItem{}, false, err
	}
	return rawItem{id: item.id, raw: compacted, fields: fields}, true, nil
}

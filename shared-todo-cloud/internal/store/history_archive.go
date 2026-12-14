package store

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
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
	size, err := candidateDocumentSize(tx, items, deletes, meta)
	if err != nil || size.fits() {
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
		item, nextSize, err := archiveBrowserItem(tx, candidate.item, size)
		if err != nil {
			return nil, err
		}
		if item == nil {
			continue
		}
		if i, ok := planned[item.id]; ok {
			items[i] = *item
		} else {
			items = append(items, *item)
		}
		size = nextSize
		if size.fits() {
			return items, nil
		}
	}
	return nil, ErrDocumentTooLarge
}

func archiveBrowserItem(tx *bolt.Tx, item rawItem, size documentSize) (*rawItem, documentSize, error) {
	// Use the prospective row so an edit's prior current note is included.
	fields, _, err := itemFields(item.raw)
	if err != nil {
		return nil, size, err
	}
	var entries, refs []json.RawMessage
	if json.Unmarshal(fields["note_history"], &entries) != nil || entries == nil {
		return nil, size, invalid("invalid_note_history")
	}
	if len(entries) == 0 {
		return nil, size, nil
	}
	if raw, ok := fields["note_history_archives"]; ok &&
		(json.Unmarshal(raw, &refs) != nil || refs == nil) {
		return nil, size, invalid("invalid_history_archive")
	}

	id := strconv.FormatInt(item.id, 10)
	quotedDomain, _ := json.Marshal(assetio.HistoryDomain)
	segment := encodeObject(map[string]json.RawMessage{
		"domain": quotedDomain, "todo_id": json.RawMessage(id), "entries": encodeArray(entries),
	})
	if len(segment) > MaxDocumentBytes {
		return nil, size, nil
	}
	sha := sha256.Sum256(segment)
	sum := hex.EncodeToString(sha[:])
	file := id + "-" + sum + ".json"
	reference, err := json.Marshal(map[string]any{
		"domain": assetio.HistoryDomain, "todo_id": item.id, "file": file, "sha256": sum,
		"bytes": len(segment), "entries": len(entries),
	})
	if err != nil {
		return nil, size, err
	}
	fields["note_history_archives"] = encodeArray(append(refs, reference))
	fields["note_history"] = json.RawMessage("[]")
	compacted := encodeObject(fields)
	before, err := measureJSON(item.raw, 2)
	if err != nil {
		return nil, size, err
	}
	after, err := measureJSON(compacted, 2)
	if err != nil {
		return nil, size, err
	}
	// A replacement keeps the same item count and root separators.
	remaining, err := subtractSize(size, before)
	if err != nil {
		return nil, size, err
	}
	nextSize, err := sumSize(remaining, after)
	if err != nil {
		return nil, size, err
	}
	if !size.reducesOverflow(nextSize) {
		return nil, size, nil
	}
	if err := assetio.VerifyHistoryReferences(item.id, refs, func(sha string) ([]byte, error) {
		asset := tx.Bucket(bBlobs).Get([]byte(sha))
		if asset == nil {
			return nil, invalid("history_asset_missing")
		}
		return asset, nil
	}); err != nil {
		return nil, size, invalid("invalid_history_archive")
	}
	_, err = putAsset(tx, Asset{
		SHA256: sum, OriginalPath: "note-history-v1/" + file, Kind: "note-history", Bytes: segment,
	})
	if err != nil {
		return nil, size, err
	}
	return &rawItem{id: item.id, raw: compacted, fields: fields}, nextSize, nil
}

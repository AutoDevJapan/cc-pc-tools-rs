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

	var options []browserArchiveOption
	for _, candidate := range candidates {
		archive, err := planBrowserArchive(candidate.item)
		if err != nil {
			return nil, err
		}
		if archive == nil {
			continue
		}
		next, err := archive.project(size)
		if err != nil {
			return nil, err
		}
		if next.fits() {
			return applyBrowserArchives(tx, items, planned, []browserArchive{*archive})
		}
		// Keep indices and size changes while searching, not every
		// candidate's copied row or serialized asset.
		options = append(options, browserArchiveOption{candidate.item, archive.archiveSizeChange})
	}

	selected, err := selectBrowserArchives(size, options)
	if err != nil {
		return nil, err
	}
	archives := make([]browserArchive, 0, len(selected))
	for _, option := range selected {
		archive, err := planBrowserArchive(option.original)
		if err != nil {
			return nil, err
		}
		if archive == nil || archive.archiveSizeChange != option.archiveSizeChange {
			return nil, invalid("invalid_history_archive_size")
		}
		archives = append(archives, *archive)
	}
	return applyBrowserArchives(tx, items, planned, archives)
}

type archiveSizeChange struct {
	before, after documentSize
}

type browserArchiveOption struct {
	original rawItem
	archiveSizeChange
}

type browserArchive struct {
	item rawItem
	archiveSizeChange
	previous []json.RawMessage
	asset    Asset
}

func (a archiveSizeChange) project(size documentSize) (documentSize, error) {
	// Replacing an existing row keeps the item count and root separators.
	remaining, err := subtractSize(size, a.before)
	if err != nil {
		return documentSize{}, err
	}
	return sumSize(remaining, a.after)
}

func selectBrowserArchives(size documentSize, archives []browserArchiveOption) ([]browserArchiveOption, error) {
	if pair, err := fittingBrowserArchivePair(size, archives); err != nil || pair != nil {
		return pair, err
	}

	// Keep the existing sequence of individually useful reductions for
	// larger requests. Work against the projection until a complete plan fits.
	var selected, deferred []browserArchiveOption
	for _, archive := range archives {
		next, err := archive.project(size)
		if err != nil {
			return nil, err
		}
		if !size.reducesOverflow(next) {
			deferred = append(deferred, archive)
			continue
		}
		selected = append(selected, archive)
		size = next
		if size.fits() {
			return selected, nil
		}
	}

	if len(selected) != 0 {
		for _, archive := range deferred {
			next, err := archive.project(size)
			if err != nil {
				return nil, err
			}
			if next.fits() {
				return append(selected, archive), nil
			}
		}
		pair, err := fittingBrowserArchivePair(size, deferred)
		if err != nil {
			return nil, err
		}
		if pair != nil {
			return append(selected, pair...), nil
		}
	}
	return nil, ErrDocumentTooLarge
}

type archiveDelta struct {
	index       int
	raw, pretty int64
}

// Search every possible pair in O(n log n). As the first archive's raw
// delta decreases, a growing prefix of the raw-ordered candidates can fit
// alongside it. Keep the two best pretty deltas in that prefix so an
// archive cannot pair with itself. Raw bounds compact, but use the same
// full-size check as a single archive before accepting any pair.
func fittingBrowserArchivePair(size documentSize, archives []browserArchiveOption) ([]browserArchiveOption, error) {
	if len(archives) < 2 {
		return nil, nil
	}
	deltas := make([]archiveDelta, len(archives))
	for i, archive := range archives {
		// Measured rows are bounded by the document/request byte limit and
		// the JSON nesting limit, so a pair's signed delta fits in int64.
		deltas[i] = archiveDelta{i, int64(archive.after.Raw) - int64(archive.before.Raw),
			int64(archive.after.Pretty) - int64(archive.before.Pretty)}
	}
	sort.SliceStable(deltas, func(i, j int) bool { return deltas[i].raw < deltas[j].raw })

	best, second, prefix := -1, -1, 0
	for i := len(deltas) - 1; i >= 0; i-- {
		first := deltas[i]
		for prefix < len(deltas) && fitsWithDelta(size.Raw, first.raw+deltas[prefix].raw) {
			switch {
			case best < 0 || deltas[prefix].pretty < deltas[best].pretty:
				best, second = prefix, best
			case second < 0 || deltas[prefix].pretty < deltas[second].pretty:
				second = prefix
			}
			prefix++
		}
		partner := best
		if partner == i {
			partner = second
		}
		if partner < 0 || !fitsWithDelta(size.Pretty, first.pretty+deltas[partner].pretty) {
			continue
		}
		left, right := &archives[first.index], &archives[deltas[partner].index]
		next, err := left.project(size)
		if err != nil {
			return nil, err
		}
		next, err = right.project(next)
		if err != nil {
			return nil, err
		}
		if next.fits() {
			return []browserArchiveOption{*left, *right}, nil
		}
	}
	return nil, nil
}

func fitsWithDelta(size uint64, delta int64) bool {
	if delta <= 0 {
		return size <= MaxDocumentBytes+uint64(-delta)
	}
	return delta <= MaxDocumentBytes && size <= MaxDocumentBytes-uint64(delta)
}

func planBrowserArchive(item rawItem) (*browserArchive, error) {
	// Use the prospective row so an edit's prior current note is included.
	fields, _, err := itemFields(item.raw)
	if err != nil {
		return nil, err
	}
	var entries, refs []json.RawMessage
	if json.Unmarshal(fields["note_history"], &entries) != nil || entries == nil {
		return nil, invalid("invalid_note_history")
	}
	if len(entries) == 0 {
		return nil, nil
	}
	if raw, ok := fields["note_history_archives"]; ok &&
		(json.Unmarshal(raw, &refs) != nil || refs == nil) {
		return nil, invalid("invalid_history_archive")
	}

	id := strconv.FormatInt(item.id, 10)
	quotedDomain, _ := json.Marshal(assetio.HistoryDomain)
	segment := encodeObject(map[string]json.RawMessage{
		"domain": quotedDomain, "todo_id": json.RawMessage(id), "entries": encodeArray(entries),
	})
	if len(segment) > MaxDocumentBytes {
		return nil, nil
	}
	sha := sha256.Sum256(segment)
	sum := hex.EncodeToString(sha[:])
	file := id + "-" + sum + ".json"
	reference, err := json.Marshal(map[string]any{
		"domain": assetio.HistoryDomain, "todo_id": item.id, "file": file, "sha256": sum,
		"bytes": len(segment), "entries": len(entries),
	})
	if err != nil {
		return nil, err
	}
	// Keep the previous refs separate from the proposed reference.
	fields["note_history_archives"] = encodeArray(append(refs, reference))
	fields["note_history"] = json.RawMessage("[]")
	compacted := encodeObject(fields)
	before, err := measureJSON(item.raw, 2)
	if err != nil {
		return nil, err
	}
	after, err := measureJSON(compacted, 2)
	if err != nil {
		return nil, err
	}
	if after.Raw >= before.Raw && after.Pretty >= before.Pretty {
		return nil, nil
	}
	return &browserArchive{
		item:              rawItem{id: item.id, raw: compacted, fields: fields},
		archiveSizeChange: archiveSizeChange{before: before, after: after},
		previous:          refs,
		asset:             Asset{SHA256: sum, OriginalPath: "note-history-v1/" + file, Kind: "note-history", Bytes: segment},
	}, nil
}

// Only the final, fitting selection reaches this point. Validate its old
// references before putting any new blobs in the existing write transaction.
func applyBrowserArchives(tx *bolt.Tx, items []rawItem, planned map[int64]int, archives []browserArchive) ([]rawItem, error) {
	for _, archive := range archives {
		if err := assetio.VerifyHistoryReferences(archive.item.id, archive.previous, func(sha string) ([]byte, error) {
			asset := tx.Bucket(bBlobs).Get([]byte(sha))
			if asset == nil {
				return nil, invalid("history_asset_missing")
			}
			return asset, nil
		}); err != nil {
			return nil, invalid("invalid_history_archive")
		}
	}
	for _, archive := range archives {
		if _, err := putAsset(tx, archive.asset); err != nil {
			return nil, err
		}
		if i, ok := planned[archive.item.id]; ok {
			items[i] = archive.item
		} else {
			items = append(items, archive.item)
		}
	}
	return items, nil
}

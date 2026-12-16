package store

import (
	"encoding/binary"
	"encoding/json"
	"math"

	bolt "go.etcd.io/bbolt"
)

var (
	bItemSizes = []byte("item_sizes_v1")
	kItemSizes = []byte("item_sizes_v1_totals")
)

// Pretty counts the item at depth two, excluding its first-line indentation.
// These are derived indexes only: building them never changes raw ledger bytes,
// revisions, state IDs, leases, history or operation receipts.
type documentSize struct {
	Count, Raw, Compact, Pretty uint64
}

func (s documentSize) bytes() []byte {
	var b [32]byte
	for i, v := range []uint64{s.Count, s.Raw, s.Compact, s.Pretty} {
		binary.BigEndian.PutUint64(b[i*8:], v)
	}
	return b[:]
}

func decodeSize(raw []byte) (documentSize, error) {
	if len(raw) != 32 {
		return documentSize{}, invalid("invalid_document_size_index")
	}
	return documentSize{Count: binary.BigEndian.Uint64(raw), Raw: binary.BigEndian.Uint64(raw[8:]),
		Compact: binary.BigEndian.Uint64(raw[16:]), Pretty: binary.BigEndian.Uint64(raw[24:])}, nil
}

func sumSize(a, b documentSize) (documentSize, error) {
	if a.Count > math.MaxUint64-b.Count || a.Raw > math.MaxUint64-b.Raw || a.Compact > math.MaxUint64-b.Compact || a.Pretty > math.MaxUint64-b.Pretty {
		return documentSize{}, invalid("invalid_document_size_index")
	}
	return documentSize{a.Count + b.Count, a.Raw + b.Raw, a.Compact + b.Compact, a.Pretty + b.Pretty}, nil
}

func subtractSize(a, b documentSize) (documentSize, error) {
	if a.Count < b.Count || a.Raw < b.Raw || a.Compact < b.Compact || a.Pretty < b.Pretty {
		return documentSize{}, invalid("invalid_document_size_index")
	}
	return documentSize{a.Count - b.Count, a.Raw - b.Raw, a.Compact - b.Compact, a.Pretty - b.Pretty}, nil
}

// measureJSON counts compact and one-space pretty bytes directly from the raw
// tokens, retaining number spellings and escapes. It does not allocate another
// complete document or a potentially much larger pretty representation.
func measureJSON(raw []byte, baseDepth uint64) (documentSize, error) {
	if !json.Valid(raw) {
		return documentSize{}, invalid("invalid_json")
	}
	result := documentSize{Count: 1, Raw: uint64(len(raw))}
	var depth uint64
	var previous byte
	quoted, escaped := false, false
	newline := func() { result.Pretty += 1 + depth + baseDepth }
	for i, ch := range raw {
		if quoted {
			result.Compact++
			result.Pretty++
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				quoted = false
			}
			previous = ch
			continue
		}
		if jsonSpace(ch) {
			continue
		}
		result.Compact++
		result.Pretty++
		switch ch {
		case '"':
			quoted = true
		case '{', '[':
			depth++
			next := i + 1
			for next < len(raw) && jsonSpace(raw[next]) {
				next++
			}
			if next < len(raw) && !(ch == '{' && raw[next] == '}' || ch == '[' && raw[next] == ']') {
				newline()
			}
		case '}', ']':
			if depth == 0 {
				return documentSize{}, invalid("invalid_json")
			}
			depth--
			if !(ch == '}' && previous == '{' || ch == ']' && previous == '[') {
				newline()
			}
		case ',':
			newline()
		case ':':
			result.Pretty++
		}
		previous = ch
	}
	return result, nil
}

func jsonSpace(ch byte) bool { return ch == ' ' || ch == '\n' || ch == '\r' || ch == '\t' }

func ensureDocumentSizeIndex(tx *bolt.Tx) error {
	control := tx.Bucket(bControl)
	if tx.Bucket(bItemSizes) != nil {
		_, err := decodeSize(control.Get(kItemSizes))
		return err
	}
	index, err := tx.CreateBucket(bItemSizes)
	if err != nil {
		return err
	}
	var total documentSize
	err = tx.Bucket(bItems).ForEach(func(k, raw []byte) error {
		size, err := measureJSON(raw, 2)
		if err != nil {
			return err
		}
		total, err = sumSize(total, size)
		if err != nil {
			return err
		}
		return index.Put(k, size.bytes())
	})
	if err != nil {
		return err
	}
	return control.Put(kItemSizes, total.bytes())
}

func updateItemSize(tx *bolt.Tx, k, raw []byte) error {
	size, err := measureJSON(raw, 2)
	if err != nil {
		return err
	}
	if size.Raw > MaxDocumentBytes || size.Compact > MaxDocumentBytes || size.Pretty > MaxDocumentBytes {
		return ErrDocumentTooLarge
	}
	index := tx.Bucket(bItemSizes)
	total, err := decodeSize(tx.Bucket(bControl).Get(kItemSizes))
	if err != nil {
		return err
	}
	if old := index.Get(k); old != nil {
		prior, err := decodeSize(old)
		if err != nil {
			return err
		}
		total, err = subtractSize(total, prior)
		if err != nil {
			return err
		}
	} else if tx.Bucket(bItems).Get(k) != nil {
		return invalid("invalid_document_size_index")
	}
	total, err = sumSize(total, size)
	if err != nil {
		return err
	}
	if err := index.Put(k, size.bytes()); err != nil {
		return err
	}
	return tx.Bucket(bControl).Put(kItemSizes, total.bytes())
}

func removeItemSize(tx *bolt.Tx, k []byte) error {
	index := tx.Bucket(bItemSizes)
	size, err := decodeSize(index.Get(k))
	if err != nil {
		return err
	}
	total, err := decodeSize(tx.Bucket(bControl).Get(kItemSizes))
	if err != nil {
		return err
	}
	total, err = subtractSize(total, size)
	if err != nil {
		return err
	}
	if err := index.Delete(k); err != nil {
		return err
	}
	return tx.Bucket(bControl).Put(kItemSizes, total.bytes())
}

func (s documentSize) limitsExceeded() documentSize {
	excess := func(size uint64) uint64 {
		if size > MaxDocumentBytes {
			return size - MaxDocumentBytes
		}
		return 0
	}
	return documentSize{Raw: excess(s.Raw), Compact: excess(s.Compact), Pretty: excess(s.Pretty)}
}

func (s documentSize) fits() bool {
	return s.limitsExceeded() == (documentSize{})
}

// An archive must reduce an actual overflow. It can spend spare space in a
// different representation, but cannot exceed its limit or worsen an overflow.
func (s documentSize) reducesOverflow(proposed documentSize) bool {
	before, after := s.limitsExceeded(), proposed.limitsExceeded()
	return after != before && after.Raw <= before.Raw && after.Compact <= before.Compact && after.Pretty <= before.Pretty
}

func checkDocumentSize(tx *bolt.Tx, meta []byte) error {
	total, err := decodeSize(tx.Bucket(bControl).Get(kItemSizes))
	if err != nil {
		return err
	}
	return checkSizeWithTotals(meta, total)
}

// This check uses the same retained index and normalized metadata as a commit.
// No item, revision, lease, or operation receipt is changed.
func checkCandidateSize(tx *bolt.Tx, items []rawItem, deletes []int64, meta []byte) error {
	size, err := candidateDocumentSize(tx, items, deletes, meta)
	if err != nil {
		return err
	}
	if !size.fits() {
		return ErrDocumentTooLarge
	}
	return nil
}

func candidateDocumentSize(tx *bolt.Tx, items []rawItem, deletes []int64, meta []byte) (documentSize, error) {
	total, err := decodeSize(tx.Bucket(bControl).Get(kItemSizes))
	if err != nil {
		return documentSize{}, err
	}
	index := tx.Bucket(bItemSizes)
	remove := func(id int64) error {
		k := key(uint64(id))
		prior := index.Get(k)
		if prior == nil && tx.Bucket(bItems).Get(k) == nil {
			return nil
		}
		size, err := decodeSize(prior)
		if err != nil {
			return err
		}
		total, err = subtractSize(total, size)
		return err
	}
	for _, item := range items {
		if err := remove(item.id); err != nil {
			return documentSize{}, err
		}
		size, err := measureJSON(item.raw, 2)
		if err != nil {
			return documentSize{}, err
		}
		total, err = sumSize(total, size)
		if err != nil {
			return documentSize{}, err
		}
	}
	for _, id := range deletes {
		if err := remove(id); err != nil {
			return documentSize{}, err
		}
	}
	return documentSizeWithTotals(meta, total)
}

func checkSizeWithTotals(meta []byte, total documentSize) error {
	size, err := documentSizeWithTotals(meta, total)
	if err != nil {
		return err
	}
	if !size.fits() {
		return ErrDocumentTooLarge
	}
	return nil
}

func documentSizeWithTotals(meta []byte, total documentSize) (documentSize, error) {
	if total.Count > MaxDocumentBytes/4 {
		return documentSize{}, ErrDocumentTooLarge
	}
	root, err := object(meta)
	if err != nil {
		return documentSize{}, err
	}
	root["items"] = json.RawMessage("[]")
	base, err := measureJSON(encodeObject(root), 0)
	if err != nil {
		return documentSize{}, err
	}
	base.Count = 0
	if total.Count != 0 {
		// Replace [] with items and commas. Pretty adds one newline and
		// depth-two indentation per item; inner indent is already indexed.
		base.Raw += total.Count - 1
		base.Compact += total.Count - 1
		base.Pretty += total.Count*4 + 1
	}
	return sumSize(base, total)
}

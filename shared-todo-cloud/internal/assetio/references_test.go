package assetio

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestHistoryReferencesValidateDuplicatesBeforeFetching(t *testing.T) {
	asset := []byte(`{"domain":"cc-todo-note-history-v1","todo_id":2,"entries":["old"]}`)
	sha := digest(asset)
	ref := func(id, count int) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"domain":"%s","todo_id":%d,"file":"2-%s.json","sha256":"%s","bytes":%d,"entries":%d}`, HistoryDomain, id, sha, sha, len(asset), count))
	}
	for _, tc := range []struct {
		name      string
		last      json.RawMessage
		wantErr   error
		wantReads int
	}{
		{"same metadata", ref(2, 1), nil, 1},
		{"different item", ref(3, 1), ErrArchiveReference, 0},
		{"different count", ref(2, 2), ErrArchiveReference, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refs := []json.RawMessage{ref(2, 1), tc.last}
			reads := 0
			fetch := func(got string) ([]byte, error) {
				if got != sha {
					t.Fatalf("unexpected requested digest: %s", got)
				}
				reads++
				return asset, nil
			}
			if err := VerifyHistoryReferences(2, refs, fetch); err != tc.wantErr || reads != tc.wantReads {
				t.Fatalf("history verification: reads=%d err=%v, want reads=%d err=%v", reads, err, tc.wantReads, tc.wantErr)
			}
		})
	}
}

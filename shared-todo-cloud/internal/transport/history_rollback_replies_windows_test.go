//go:build windows

package transport

import (
	"encoding/json"
	"testing"
)

func TestRollbackRestoreReceipt(t *testing.T) {
	for _, tc := range []struct {
		name     string
		id       int
		apply    bool
		count    int
		response string
		valid    bool
	}{
		{"preview second item", 2, false, 1, `{"id":2,"apply":false,"saved":false,"restored_entries":1}`, true},
		{"first item applied", 1, true, 2, `{"id":1,"apply":true,"saved":true,"restored_entries":2}`, true},
		{"repeat applied", 1, true, 0, `{"id":1,"apply":true,"saved":false,"restored_entries":0}`, true},
		{"empty preview", 2, false, 0, `{"id":2,"apply":false,"saved":false,"restored_entries":0}`, true},
		{"number only", 1, false, 0, `{"id":1}`, false},
		{"missing preview flags", 1, false, 102, `{"id":1,"restored_entries":102}`, false},
		{"missing reapply fields", 1, true, 0, `{"id":1,"apply":true}`, false},
		{"null reapply saved", 1, true, 0, `{"id":1,"apply":true,"saved":null,"restored_entries":0}`, false},
		{"null reapply fields", 1, true, 0, `{"id":1,"apply":true,"saved":null,"restored_entries":null}`, false},
		{"wrong id", 2, false, 1, `{"id":1,"apply":false,"saved":false,"restored_entries":1}`, false},
		{"applied during preview", 2, false, 1, `{"id":2,"apply":true,"saved":false,"restored_entries":1}`, false},
		{"saved during preview", 2, false, 1, `{"id":2,"apply":false,"saved":true,"restored_entries":1}`, false},
		{"wrong count", 2, false, 1, `{"id":2,"apply":false,"saved":false,"restored_entries":2}`, false},
		{"missing apply", 2, false, 1, `{"id":2,"saved":false,"restored_entries":1}`, false},
		{"null apply", 1, false, 1, `{"id":1,"apply":null,"saved":false,"restored_entries":1}`, false},
		{"missing saved", 1, true, 0, `{"id":1,"apply":true,"restored_entries":0}`, false},
		{"null saved", 2, false, 1, `{"id":2,"apply":false,"saved":null,"restored_entries":1}`, false},
		{"missing count", 1, true, 0, `{"id":1,"apply":true,"saved":false}`, false},
		{"null count", 2, false, 0, `{"id":2,"apply":false,"saved":false,"restored_entries":null}`, false},
		{"string boolean", 2, false, 1, `{"id":2,"apply":"false","saved":false,"restored_entries":1}`, false},
		{"missing id", 2, false, 1, `{"apply":false,"saved":false,"restored_entries":1}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkRestoreReceipt([]byte(tc.response), tc.id, tc.apply, tc.count)
			if (err == nil) != tc.valid {
				t.Fatalf("want valid=%t, got %v", tc.valid, err)
			}
		})
	}
}

func TestRollbackHistoryPage(t *testing.T) {
	entry := json.RawMessage(`{"note":"a"}`)
	one := []json.RawMessage{entry}
	three := []json.RawMessage{entry, entry, json.RawMessage(`{"note":"b"}`)}
	for _, tc := range []struct {
		name              string
		id, offset, limit int
		want              []json.RawMessage
		response          string
		valid             bool
	}{
		{"second item", 2, 0, 20, one, `{"id":2,"offset":0,"total":1,"entries":[{"note":"a"}],"next_offset":null}`, true},
		{"empty", 2, 0, 20, nil, `{"id":2,"offset":0,"total":0,"entries":[],"next_offset":null}`, true},
		{"nonterminal", 1, 0, 2, three, `{"id":1,"offset":0,"total":3,"entries":[{"note":"a"},{"note":"a"}],"next_offset":2}`, true},
		{"last page", 1, 2, 2, three, `{"id":1,"offset":2,"total":3,"entries":[{"note":"b"}],"next_offset":null}`, true},
		{"second item extra page", 2, 0, 20, one, `{"id":2,"offset":0,"total":2,"entries":[{"note":"a"}],"next_offset":1}`, false},
		{"wrong id", 2, 0, 20, one, `{"id":1,"offset":0,"total":1,"entries":[{"note":"a"}],"next_offset":null}`, false},
		{"wrong total", 2, 0, 20, one, `{"id":2,"offset":0,"total":2,"entries":[{"note":"a"}],"next_offset":null}`, false},
		{"wrong offset", 2, 0, 20, one, `{"id":2,"offset":1,"total":1,"entries":[{"note":"a"}],"next_offset":null}`, false},
		{"missing offset", 2, 0, 20, one, `{"id":2,"total":1,"entries":[{"note":"a"}],"next_offset":null}`, false},
		{"null offset", 1, 0, 20, one, `{"id":1,"offset":null,"total":1,"entries":[{"note":"a"}],"next_offset":null}`, false},
		{"missing total", 1, 0, 20, nil, `{"id":1,"offset":0,"entries":[],"next_offset":null}`, false},
		{"null total", 2, 0, 20, nil, `{"id":2,"offset":0,"total":null,"entries":[],"next_offset":null}`, false},
		{"missing entries", 2, 0, 20, nil, `{"id":2,"offset":0,"total":0,"next_offset":null}`, false},
		{"null entries", 2, 0, 20, nil, `{"id":2,"offset":0,"total":0,"entries":null,"next_offset":null}`, false},
		{"missing end", 2, 0, 20, one, `{"id":2,"offset":0,"total":1,"entries":[{"note":"a"}]}`, false},
		{"extra cursor", 2, 0, 20, one, `{"id":2,"offset":0,"total":1,"entries":[{"note":"a"}],"next_offset":1}`, false},
		{"early end", 1, 0, 2, three, `{"id":1,"offset":0,"total":3,"entries":[{"note":"a"},{"note":"a"}],"next_offset":null}`, false},
		{"wrong cursor", 1, 0, 2, three, `{"id":1,"offset":0,"total":3,"entries":[{"note":"a"},{"note":"a"}],"next_offset":1}`, false},
		{"short page", 1, 0, 2, three, `{"id":1,"offset":0,"total":3,"entries":[{"note":"a"}],"next_offset":2}`, false},
		{"wrong entry", 1, 2, 2, three, `{"id":1,"offset":2,"total":3,"entries":[{"note":"a"}],"next_offset":null}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkHistoryPage([]byte(tc.response), tc.id, tc.offset, tc.limit, tc.want)
			if (err == nil) != tc.valid {
				t.Fatalf("want valid=%t, got %v", tc.valid, err)
			}
		})
	}
}

func TestRollbackMissingFileError(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stderr  string
		missing bool
	}{
		{"Windows file not found", "todo_history: The system cannot find the file specified. (os error 2)\n", true},
		{"localized", "todo_history: 指定されたファイルが見つかりません。 (os error 2)\r\n", true},
		{"path too long", "todo_history: The filename or extension is too long. (os error 206)\n", false},
		{"similar number", "todo_history: device error (os error 20)", false},
		{"path not found", "todo_history: path missing (os error 3)", false},
		{"access denied", "todo_history: access denied (os error 5)", false},
		{"wrong subsystem", "todo_store_io: file not found (os error 2)", false},
		{"text mention", "todo_history: expected os error 2", false},
		{"earlier error", "todo_history: missing (os error 2)\naccess denied (os error 5)", false},
		{"trailing cause", "todo_history: missing (os error 2): retry failed", false},
		{"other failure", "todo_history: archive bytes differ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if historyErrorMatches([]byte(tc.stderr), "os error 2") != tc.missing {
				t.Fatal("misclassified history file error")
			}
		})
	}
}

func TestRollbackUnconfirmedOutcome(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		valid          bool
	}{
		{"exact code", `{"error":"todo_remote_commit_unconfirmed","message":"pending"}`, true},
		{"code in message", `{"error":"another_error","message":"todo_remote_commit_unconfirmed"}`, false},
		{"suffix", `{"error":"todo_remote_commit_unconfirmed_extra"}`, false},
		{"missing code", `{"message":"pending"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := requireHistoryFields([]byte(tc.response), map[string]any{"error": "todo_remote_commit_unconfirmed"})
			if (err == nil) != tc.valid {
				t.Fatalf("want valid=%t, got %v", tc.valid, err)
			}
		})
	}
}

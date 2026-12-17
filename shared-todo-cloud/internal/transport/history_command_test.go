package transport

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func historyErrorMatches(stderr []byte, reason string) bool {
	line := strings.TrimSpace(string(stderr))
	if strings.ContainsAny(line, "\r\n") {
		return false
	}
	switch reason {
	case "os error 2":
		// The Windows message is localized. Match the complete Rust OS error
		// suffix from the history reader, never the prefix of e.g. error 206.
		detail, ok := strings.CutPrefix(line, "todo_history: ")
		message, found := strings.CutSuffix(detail, " (os error 2)")
		return ok && found && message != "" && !strings.Contains(message, "(os error ")
	case "todo_store_too_large":
		return strings.HasPrefix(line, reason+": ")
	case "todo_remote_cache_revision_mismatch":
		return line == "todo_store_io: "+reason
	default:
		return line == "todo_history: "+reason
	}
}

// Report only known error labels, never the message, path or arbitrary
// output supplied by a subprocess. Some errors contain the full note.
func historyFailureReason(stderr []byte) string {
	line := strings.TrimSpace(string(stderr))
	if line == "" {
		return "no error output"
	}
	for _, reason := range []string{"os error 2", "archive bytes differ", "todo_remote_operation_failed"} {
		if historyErrorMatches(stderr, reason) {
			return "todo_history: " + reason
		}
	}
	if historyErrorMatches(stderr, "todo_remote_cache_revision_mismatch") {
		return "todo_store_io: todo_remote_cache_revision_mismatch"
	}
	if historyErrorMatches(stderr, "todo_store_too_large") {
		return "todo_store_too_large"
	}
	if strings.HasPrefix(line, "todo_history: ") && !strings.ContainsAny(line, "\r\n") {
		for _, code := range []string{"3", "5", "20", "206"} {
			if strings.HasSuffix(line, " (os error "+code+")") {
				return "todo_history: os error " + code
			}
		}
	}
	var outcome struct{ Error string }
	if json.Unmarshal(stderr, &outcome) == nil {
		switch outcome.Error {
		case "todo_remote_commit_unconfirmed", "todo_remote_cache_resync_required":
			return outcome.Error
		}
	}
	return "unrecognized error"
}

func historyDiagnostic(args []string, code int, stderr []byte, elapsed time.Duration, timeout bool) string {
	command := "unknown command"
	if len(args) > 0 {
		switch args[0] {
		case "archive-history", "restore-history", "history", "capacity-status", "list", "edit", "progress", "add", "done":
			command = args[0]
		}
		if (command == "restore-history" || command == "archive-history") && len(args) == 3 && args[2] == "--apply" {
			command += " --apply"
		}
	}
	summary := fmt.Sprintf("%s exit=%d elapsed=%s", command, code, elapsed.Round(time.Millisecond))
	switch {
	case timeout:
		return summary + " reason=timeout"
	case code < 0:
		return summary + " reason=process error"
	case code != 0:
		return summary + " reason=" + historyFailureReason(stderr)
	default:
		return summary
	}
}

func TestHistoryCommandDiagnostics(t *testing.T) {
	const private = "synthetic-private-detail"
	for _, tc := range []struct {
		name    string
		args    []string
		code    int
		stderr  string
		timeout bool
		want    string
	}{
		{"success", []string{"edit", "1", "--note-file", private}, 0, private, false, "edit exit=0 elapsed=23ms"},
		{"from history", []string{"restore-history", "1"}, 1, "todo_history: archive bytes differ", false, "restore-history exit=1 elapsed=23ms reason=todo_history: archive bytes differ"},
		{"IO", []string{"capacity-status"}, 1, "todo_store_io: todo_remote_cache_revision_mismatch", false, "capacity-status exit=1 elapsed=23ms reason=todo_store_io: todo_remote_cache_revision_mismatch"},
		{"path too long", []string{"history", "1"}, 1, "todo_history: " + private + " (os error 206)", false, "history exit=1 elapsed=23ms reason=todo_history: os error 206"},
		{"timeout after stderr", []string{"history", "1"}, 1, "todo_history: missing (os error 2)", true, "history exit=1 elapsed=23ms reason=timeout"},
		{"unknown text", []string{"list", private}, 1, strings.Repeat(private, 1000), false, "list exit=1 elapsed=23ms reason=unrecognized error"},
		{"extra lines", []string{"history"}, 1, "todo_history: archive bytes differ\n" + private, false, "history exit=1 elapsed=23ms reason=unrecognized error"},
		{"structured", []string{"restore-history", "1", "--apply"}, 76, `{"error":"todo_remote_commit_unconfirmed","message":"synthetic-private-detail"}`, false, "restore-history --apply exit=76 elapsed=23ms reason=todo_remote_commit_unconfirmed"},
		{"unknown code", []string{"list", private}, 76, `{"error":"synthetic-private-detail"}`, false, "list exit=76 elapsed=23ms reason=unrecognized error"},
		{"unknown command", []string{private}, 1, "", false, "unknown command exit=1 elapsed=23ms reason=no error output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := historyDiagnostic(tc.args, tc.code, []byte(tc.stderr), 23*time.Millisecond, tc.timeout)
			if got != tc.want || strings.Contains(got, private) {
				t.Fatal("incorrect or unsanitized CLI diagnostic")
			}
		})
	}
}

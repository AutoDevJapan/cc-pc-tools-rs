//go:build windows

package transport

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var historyRollback = flag.Bool("history-rollback", false, "run the Windows rollback suite with two prepared release pairs")

type rollbackPairs struct{ current, previous historyPair }

// No fixture lookup or binary reads in normal runs. A partial previous pair
// is a setup error even when the dedicated run flag was forgotten.
func (p rollbackPairs) ready(dedicated bool) (bool, error) {
	if (p.previous.cli == "") != (p.previous.bridge == "") || (dedicated && p.previous.cli == "") {
		return false, fmt.Errorf("previous pair requires TODO_REMOTE_TEST_PREVIOUS_CLI and TODO_REMOTE_TEST_PREVIOUS_BRIDGE")
	}
	if !dedicated {
		return false, nil
	}
	if p.current.cli == "" || p.current.bridge == "" {
		return false, fmt.Errorf("current pair requires TODO_REMOTE_TEST_CLI and TODO_REMOTE_TEST_BRIDGE")
	}
	seen := make(map[[sha256.Size]byte]string)
	for _, input := range []struct{ role, path string }{
		{"current CLI", p.current.cli}, {"current bridge", p.current.bridge},
		{"previous CLI", p.previous.cli}, {"previous bridge", p.previous.bridge},
	} {
		if !filepath.IsAbs(input.path) {
			return false, fmt.Errorf("%s: absolute path required", input.role)
		}
		info, err := os.Stat(input.path)
		if err != nil {
			return false, fmt.Errorf("%s unavailable", input.role)
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return false, fmt.Errorf("%s: non-empty regular file required", input.role)
		}
		f, err := os.Open(input.path)
		if err != nil {
			return false, fmt.Errorf("%s unavailable", input.role)
		}
		hash := sha256.New()
		n, err := io.Copy(hash, f)
		closeErr := f.Close()
		if err != nil || closeErr != nil || n != info.Size() {
			return false, fmt.Errorf("%s: incomplete read", input.role)
		}
		sum := [sha256.Size]byte(hash.Sum(nil))
		if other, ok := seen[sum]; ok {
			return false, fmt.Errorf("%s and %s must be distinct binaries", other, input.role)
		}
		seen[sum] = input.role
	}
	return true, nil
}

// Exercise admission without invoking any of the supplied files. A current
// CLI or bridge alone is valid for unrelated tests in this package.
func TestRollbackFixtureSelection(t *testing.T) {
	dir := t.TempDir()
	file := func(name, body string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		historyMust(t, os.WriteFile(p, []byte(body), 0600))
		return p
	}
	current := historyPair{file("cli.exe", "current cli"), file("bridge.exe", "current bridge")}
	old := historyPair{file("prior-cli.exe", "previous cli"), file("prior-bridge.exe", "previous bridge")}
	empty := historyPair{}
	for _, tc := range []struct {
		name       string
		dedicated  bool
		now, prior historyPair
		wantRun    bool
		wantErr    string
	}{
		{"default", false, empty, empty, false, ""},
		{"current fixtures only", false, current, empty, false, ""},
		{"other CLI test", false, historyPair{cli: "unrelated"}, empty, false, ""},
		{"no implicit launch", false, current, old, false, ""},
		{"previous CLI only", false, current, historyPair{cli: old.cli}, false, "previous pair"},
		{"previous bridge only", true, current, historyPair{bridge: old.bridge}, false, "previous pair"},
		{"dedicated missing", true, current, empty, false, "previous pair"},
		{"missing current CLI", true, historyPair{bridge: current.bridge}, old, false, "current pair"},
		{"missing current bridge", true, historyPair{cli: current.cli}, old, false, "current pair"},
		{"relative", true, current, historyPair{old.cli, "relative.exe"}, false, "absolute"},
		{"missing file", true, current, historyPair{old.cli, filepath.Join(dir, "missing.exe")}, false, "unavailable"},
		{"directory", true, current, historyPair{dir, old.bridge}, false, "regular"},
		{"empty", true, current, historyPair{file("empty.exe", ""), old.bridge}, false, "regular"},
		{"same path", true, current, historyPair{current.cli, old.bridge}, false, "distinct"},
		{"duplicate contents", true, current, historyPair{old.cli, file("copy.exe", "current bridge")}, false, "distinct"},
		{"reused across roles", true, current, historyPair{old.cli, old.cli}, false, "distinct"},
		{"four prepared files", true, current, old, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run, err := (rollbackPairs{tc.now, tc.prior}).ready(tc.dedicated)
			if run != tc.wantRun || (tc.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("got run=%t err=%v, want run=%t error containing %q", run, err, tc.wantRun, tc.wantErr)
			}
		})
	}
}

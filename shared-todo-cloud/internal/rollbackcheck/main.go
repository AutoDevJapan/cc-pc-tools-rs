// Command rollbackcheck validates one dedicated go test -json run on stdin.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	transport = "autodevjapan/shared-todo-cloud/internal/transport"
	suite     = "TestHistoryRollback"
)

type eventState uint8

const (
	pending eventState = iota
	running
	passed
)

func check(r io.Reader) error {
	// Pin the contract independently of the emitted log. A renamed case or a
	// Go-generated duplicate such as PerReader#01 cannot fill a missing slot.
	cases := map[string]eventState{
		suite + "/PerReader":               pending,
		suite + "/AfterAnotherWriter":      pending,
		suite + "/RestoreOnce":             pending,
		suite + "/WhenRestoreExceedsLimit": pending,
		suite + "/DamagedReplica":          pending,
		suite + "/RepeatedReference":       pending,
		suite + "/LostRestoreReceipt":      pending,
	}
	var pkgState, suiteState eventState
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 4096), 1<<20)
	for line := 1; lines.Scan(); line++ {
		var e struct{ Action, Package, Test, Output string }
		if err := json.Unmarshal(lines.Bytes(), &e); err != nil {
			return fmt.Errorf("line %d: invalid Go test JSON: %w", line, err)
		}
		if e.Package != transport || pkgState == passed {
			return fmt.Errorf("line %d: expected one %s run", line, transport)
		}
		if e.Action == "output" {
			// Output contributes no result. It must belong to an active test or package.
			state := pkgState
			if e.Test == suite {
				state = suiteState
			} else if e.Test != "" {
				state = cases[e.Test]
			}
			if state != running {
				return fmt.Errorf("line %d: output for inactive or unknown test %q", line, e.Test)
			}
			if strings.Contains(e.Output, "WARNING: DATA RACE") || strings.Contains(e.Output, "race detected during execution") {
				return fmt.Errorf("line %d: data race reported", line)
			}
			continue
		}
		if e.Test == "" {
			switch {
			case e.Action == "start" && pkgState == pending:
				pkgState = running
			case e.Action == "pass" && suiteState == passed:
				pkgState = passed
			default:
				return fmt.Errorf("line %d: unexpected package event %q", line, e.Action)
			}
			continue
		}
		if pkgState != running {
			return fmt.Errorf("line %d: test outside package run", line)
		}
		if e.Test == suite {
			switch {
			case e.Action == "run" && suiteState == pending:
				suiteState = running
			case e.Action == "pass" && suiteState == running:
				for name, state := range cases {
					if state != passed {
						return fmt.Errorf("%s did not run and pass once", name)
					}
				}
				suiteState = passed
			default:
				return fmt.Errorf("line %d: unexpected suite event %q", line, e.Action)
			}
			continue
		}
		state, known := cases[e.Test]
		if !known || suiteState != running {
			return fmt.Errorf("line %d: unexpected test %q", line, e.Test)
		}
		switch {
		case e.Action == "run" && state == pending:
			cases[e.Test] = running
		case e.Action == "pass" && state == running:
			cases[e.Test] = passed
		default:
			return fmt.Errorf("line %d: unexpected %q for %s", line, e.Action, e.Test)
		}
	}
	if err := lines.Err(); err != nil {
		return err
	}
	if pkgState != passed {
		return fmt.Errorf("incomplete or empty %s run", suite)
	}
	return nil
}

func main() {
	if err := check(os.Stdin); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("TestHistoryRollback: all seven expected cases ran and passed exactly once")
}

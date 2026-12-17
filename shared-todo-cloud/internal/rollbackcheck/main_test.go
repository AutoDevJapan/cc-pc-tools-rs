package main

import (
	"fmt"
	"strings"
	"testing"
)

// Keep the fixture independent of the checker's expected-name list.
const pkg = "autodevjapan/shared-todo-cloud/internal/transport"
const group = "TestHistoryRollback"

func event(action, test string) string {
	if test == "" {
		return fmt.Sprintf("{\"Action\":%q,\"Package\":%q}\n", action, pkg)
	}
	return fmt.Sprintf("{\"Action\":%q,\"Package\":%q,\"Test\":%q}\n", action, pkg, test)
}

func TestCheck(t *testing.T) {
	var cases []string
	for _, name := range []string{"PerReader", "AfterAnotherWriter", "RestoreOnce", "WhenRestoreExceedsLimit", "DamagedReplica", "RepeatedReference", "LostRestoreReceipt"} {
		cases = append(cases, event("run", group+"/"+name)+event("pass", group+"/"+name))
	}
	prefix := event("start", "") + event("run", group)
	body := strings.Join(cases, "")
	end := event("pass", group) + event("pass", "")
	valid := prefix + body + end
	first := group + "/PerReader"
	rest := strings.Join(cases[1:], "")
	run, pass := event("run", first), event("pass", first)
	warning := `{"Action":"build-output","ImportPath":"fixture","Output":"warning"}` + "\n"
	for _, tc := range []struct{ name, input string }{
		{"complete", valid},
		{"compiler warning", warning + valid},
		{"swap first and last", prefix + cases[6] + strings.Join(cases[1:6], "") + cases[0] + end},
		{"other case order", prefix + rest + cases[0] + end},
		{"with output", prefix + run + event("output", first) + pass + rest + end},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := check(strings.NewReader(tc.input)); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, tc := range []struct{ name, input string }{
		{"empty", ""},
		{"warning only", warning},
		{"failed build", strings.Replace(warning, "build-output", "build-fail", 1) + valid},
		{"test disguised as build output", prefix + event("build-output", first) + body + end},
		{"incomplete JSON", valid + "{"},
		{"missing package start", event("run", group) + body + end},
		{"missing package end", prefix + body + event("pass", group)},
		{"missing parent run", event("start", "") + body + end},
		{"missing parent pass", prefix + body + event("pass", "")},
		{"parent pass before cases", prefix + end + body},
		{"wrong package", strings.ReplaceAll(valid, pkg, "other/transport")},
		{"one foreign event", strings.Replace(valid, run, strings.Replace(run, pkg, "other", 1), 1)},
		{"missing case", prefix + rest + end},
		{"different name", strings.ReplaceAll(valid, "PerReader", "NewCase")},
		{"wrong case", strings.ReplaceAll(valid, "PerReader", "perReader")},
		{"missing run", prefix + pass + rest + end},
		{"missing pass", prefix + run + rest + end},
		{"reverse", prefix + pass + run + rest + end},
		{"double run", prefix + run + body + end},
		{"double pass", prefix + body + pass + end},
		{"double execution", prefix + body + cases[0] + end},
		{"skip", prefix + run + event("skip", first) + rest + end},
		{"skip and substitute", prefix + run + event("skip", first) + rest + strings.ReplaceAll(cases[0], "PerReader", "PerReader#01") + end},
		{"fail then pass", prefix + run + event("fail", first) + pass + rest + end},
		{"fail group", prefix + body + event("fail", group) + end},
		{"failed package", prefix + body + event("pass", group) + event("fail", "")},
		{"race", prefix + strings.Replace(event("output", group), "}", `,"Output":"WARNING: DATA RACE"}`, 1) + body + end},
		{"unknown action", prefix + event("ignored", group) + body + end},
		{"unknown output", prefix + event("output", group+"/Unregistered") + body + end},
		{"late case output", prefix + body + event("output", first) + end},
		{"invented suffix", strings.ReplaceAll(valid, "PerReader", "PerReader#01")},
		{"skip after pass", prefix + body + event("skip", first) + end},
		{"extra parent run", prefix + event("run", group) + body + end},
		{"unexpected extra", prefix + body + event("run", group+"/Extra") + event("pass", group+"/Extra") + end},
		{"duplicated stream", valid + valid},
		{"trailing fail", valid + event("fail", "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := check(strings.NewReader(tc.input)); err == nil {
				t.Fatal("accepted invalid run")
			}
		})
	}
}

//go:build windows

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

const producerFixtureMode = "UNSLOP_OWNED_PRODUCER_TEST"
const producerFixtureArg = "-test.run=^TestUnslopProducerNativeChild$"

func producerFixtureReady() askProducerReady {
	return askProducerReady{
		Domain: "godd-unslop-held-producer-v1", Phase: "ready",
		Nonce: strings.Repeat("a", 32), Source: strings.Repeat("b", 40), InputManifestSHA: strings.Repeat("c", 64),
		ArtifactSHA: strings.Repeat("d", 64), ArtifactBytes: 17, ArtifactIdentity: softwareIdentity{"2", "3", "4"},
		EvidenceSHA: strings.Repeat("e", 64), EvidenceBytes: 53, EvidenceIdentity: softwareIdentity{"2", "5", "6"},
		CompilerProcess: unslopProcessIdentity{PID: 7, Created: 81},
	}
}

func TestUnslopProducerNativeChild(t *testing.T) {
	mode := os.Getenv(producerFixtureMode)
	if mode == "" {
		return
	}
	if mode == "descendant" {
		time.Sleep(15 * time.Second)
		os.Exit(0)
	}
	if !askWorkerParent() {
		os.Exit(10)
	}
	if mode == "with-descendant" || mode == "held-output" {
		child := exec.Command(os.Args[0], producerFixtureArg)
		child.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
		child.Env = append(os.Environ(), producerFixtureMode+"=descendant")
		if mode == "held-output" {
			child.Stdout, child.Stderr = os.Stdout, os.Stderr
		}
		if child.Start() != nil {
			os.Exit(11)
		}
	}
	ready := producerFixtureReady()
	final := askProducerFinal{Ready: ready, Phase: "ack_received", ACKReceived: true}
	switch mode {
	case "wrong-source":
		ready.Source = strings.Repeat("f", 40)
	case "wrong-manifest":
		ready.InputManifestSHA = strings.Repeat("f", 64)
	}
	wire, err := json.Marshal(ready)
	if err != nil {
		os.Exit(15)
	}
	if mode == "duplicate-ready" {
		wire = bytes.Replace(wire, []byte(`"file_id":"3"`), []byte(`"file_id":"3","FILE_ID":"3"`), 1)
	}
	wire = append(wire, '\n')
	if mode == "premature-final" {
		raw, _ := json.Marshal(final)
		wire = append(append(wire, raw...), '\n')
	}
	if _, err := os.Stdout.Write(wire); err != nil {
		os.Exit(16)
	}

	stdin := bufio.NewReaderSize(os.Stdin, 4096)
	ack, err := stdin.ReadSlice('\n')
	if err == io.EOF && len(ack) == 0 {
		os.Exit(12)
	}
	want := fmt.Sprintf(`{"domain":"%s","nonce":"%s","source":"%s","input_manifest_sha256":"%s","artifact_sha256":"%s","artifact_identity":{"volume":"2","file_id":"3","created":"4"},"evidence_sha256":"%s"}`+"\n",
		ready.Domain, ready.Nonce, ready.Source, ready.InputManifestSHA, ready.ArtifactSHA, ready.EvidenceSHA)
	if err != nil || string(ack) != want {
		os.Exit(13)
	}
	if _, err := stdin.ReadByte(); err != io.EOF {
		os.Exit(14)
	}
	if mode == "wrong-final" {
		final.Ready.ArtifactIdentity.FileID = "999"
	}
	if mode == "partial-final" {
		if _, err := os.Stdout.Write([]byte(`{"ack_received":true}`)); err != nil {
			os.Exit(17)
		}
		os.Exit(0)
	}
	if mode == "premature-final" || json.NewEncoder(os.Stdout).Encode(final) != nil {
		os.Exit(17)
	}
	if mode == "extra-frame" {
		_, _ = io.WriteString(os.Stdout, "\n")
	}
	if mode == "nonzero-exit" {
		os.Exit(18)
	}
	os.Exit(0)
}

func TestUnslopProducerNativeHandshake(t *testing.T) {
	for _, tc := range []struct {
		mode         string
		hold, accept bool
		exit         int
		total        uint32
	}{
		{mode: "normal", hold: true, accept: true, total: 1},
		{mode: "with-descendant", hold: true, accept: true, total: 2},
		{mode: "wrong-source", exit: 12, total: 1},
		{mode: "wrong-manifest", exit: 12, total: 1},
		{mode: "collection-unknown-before-ack", exit: 12, total: 1},
		{mode: "duplicate-ready", exit: 12, total: 1},
		{mode: "hold-refused", hold: true, exit: 12, total: 1},
		{mode: "premature-final", exit: 12, total: 1},
		{mode: "wrong-final", hold: true, total: 1},
		{mode: "partial-final", hold: true, total: 1},
		{mode: "extra-frame", hold: true, total: 1},
		{mode: "nonzero-exit", hold: true, exit: 18, total: 1},
		{mode: "held-output", hold: true, total: 2},
		{mode: "uncollected", hold: true, total: 1},
		{mode: "canceled", hold: true, exit: -1, total: 1},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			ctx = context.WithValue(ctx, askChildEnvironment{}, map[string]string{producerFixtureMode: tc.mode})
			faults := askStrictJobFaults{
				failWaitOnce: tc.mode == "uncollected", failListOnce: tc.mode == "collection-unknown-before-ack",
				captureDiagnostics: tc.mode == "with-descendant",
			}
			ctx = context.WithValue(ctx, askStrictJobFaultKey{}, &faults)

			want := producerFixtureReady()
			expected := askProducerExpected{want.Nonce, want.Source, want.InputManifestSHA}
			var root askNativeProcess
			calls := 0
			result, err := askOwnedUnslopProducer(ctx, []string{producerFixtureArg}, expected,
				func(_ context.Context, actual askNativeProcess, ready askProducerReady) bool {
					calls++
					if tc.mode == "canceled" {
						cancel()
					}
					root = actual
					return ready == want && actual.PID != 0 && actual.Creation != 0 && tc.mode != "hold-refused"
				})

			child := result.Child
			if (err == nil) != tc.accept || result.ACKReceived != tc.accept {
				t.Fatalf("verified ACK = %t, error = %v, worker exit = %d", result.ACKReceived, err, child.Exit)
			}
			wantCalls := 0
			if tc.hold {
				wantCalls = 1
			}
			if calls != wantCalls || (child.Exit != tc.exit && tc.exit >= 0) {
				t.Fatalf("hold called %d times, worker exit = %d", calls, child.Exit)
			}
			if !child.Assigned || !child.Started || !child.WaitVerified || child.TimedOut != (tc.mode == "canceled") ||
				!faults.zeroObserved || !child.CollectionTotalKnown || child.CollectionTotal < tc.total || len(child.Raw) != 0 {
				t.Fatalf("unexpected worker evidence: %+v", child)
			}
			if tc.hold && (root.PID != child.CollectionRootPID || root.Creation != child.CollectionRootCreation) {
				t.Fatal("Ready admission and final collection did not use the same root generation")
			}
			if tc.accept {
				if !child.ResultStdoutComplete || !child.ResultStderrComplete || !askStrictJobResultComplete(child, root) {
					t.Fatal("completion lacked both EOFs and the full original Job")
				}
				t.Logf("verified ACK and EOFs: Job total=%d held=%d signalled=%d root generation matched", child.CollectionTotal, child.CollectionObserved, child.CollectionSignalled)
			}
			if tc.mode == "held-output" && (child.ResultStdoutComplete || child.ResultStderrComplete) {
				t.Fatal("forced drain was accepted as natural EOF")
			}
			if tc.mode == "with-descendant" {
				descendantPinned := false
				for _, member := range faults.finalMembers {
					if !member.Root && member.CreationNonZero && member.ImagePathClass == "same_path" {
						descendantPinned = true
					}
				}
				if !descendantPinned {
					t.Fatal("original Job did not verify the dedicated descendant")
				}
			}
			if tc.mode == "uncollected" && (!faults.waitFaultSeen || child.Reaped) ||
				tc.mode == "collection-unknown-before-ack" && (!faults.listFaultSeen || child.Reaped) {
				t.Fatal("unknown strict Job collection was not exercised or was reported as reaped")
			}
			if tc.mode == "canceled" && !errors.Is(err, context.Canceled) {
				t.Fatal("explicit cancellation was lost")
			}
		})
	}
}

type producerShortACKWriter struct{}

func (producerShortACKWriter) Write(p []byte) (int, error) {
	return len(p) - 1, nil
}

func TestUnslopProducerCannotAdvanceAfterShortACKWrite(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := producerFixtureReady()
	exchange := &askProducerExchange{
		ctx: ctx, cancel: cancel,
		expected: askProducerExpected{ready.Nonce, ready.Source, ready.InputManifestSHA},
		hold:     func(context.Context, askNativeProcess, askProducerReady) bool { return true },
		ready:    make(chan []byte, 1), root: askNativeProcess{PID: 123, Creation: 456},
	}
	raw, err := json.Marshal(ready)
	if err != nil {
		t.Fatal(err)
	}
	exchange.ready <- raw
	if n, err := exchange.WriteTo(producerShortACKWriter{}); n == 0 || !errors.Is(err, errAskProducerExchange) {
		t.Fatalf("short write was accepted: %d %v", n, err)
	}
	final, err := json.Marshal(askProducerFinal{Ready: ready, Phase: "ack_received", ACKReceived: true})
	if err != nil {
		t.Fatal(err)
	}
	if exchange.finalMatches(append(final, '\n')) {
		t.Fatal("matching Final repaired a short ACK write")
	}
}

func TestUnslopProducerRejectsUnqualifiedLaunch(t *testing.T) {
	for _, name := range []string{"missing-owner", "missing-deadline", "wrong-source-format", "canceled", "mixed-capture", "mixed-history"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			calls := 0
			hold := func(context.Context, askNativeProcess, askProducerReady) bool { calls++; return true }
			ready := producerFixtureReady()
			expected := askProducerExpected{ready.Nonce, ready.Source, ready.InputManifestSHA}
			switch name {
			case "missing-owner":
				hold = nil
			case "missing-deadline":
				ctx = context.Background()
			case "wrong-source-format":
				expected.Source = "synthetic"
			case "canceled":
				cancel()
			case "mixed-capture":
				ctx = context.WithValue(ctx, askChildCaptureKey{}, askChildCapture{})
			case "mixed-history":
				ctx = context.WithValue(ctx, unslopHistoryProtocolKey{}, unslopHistoryProtocol{})
			}
			ctx = context.WithValue(ctx, askChildEnvironment{}, map[string]string{producerFixtureMode: "normal"})
			result, err := askOwnedUnslopProducer(ctx, []string{producerFixtureArg}, expected, hold)
			if err == nil || result.ACKReceived || result.Child.Started || calls != 0 {
				t.Fatalf("unqualified context reached the worker: %v %+v", err, result)
			}
		})
	}
}

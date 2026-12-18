//go:build windows

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"testing"
	"time"
)

const sessionTestMode = "UNSLOP_SESSION_TEST_MODE"
const sessionTestReady = "UNSLOP_SESSION_TEST_READY"
const sessionTestWorker = "-test.run=^TestUnslopSessionWorker$"

func TestUnslopSessionWorker(t *testing.T) {
	mode := os.Getenv(sessionTestMode)
	if mode == "" {
		return
	}
	if !askWorkerParent() {
		os.Exit(10)
	}
	var ready askProducerReady
	if json.Unmarshal([]byte(os.Getenv(sessionTestReady)), &ready) != nil {
		os.Exit(11)
	}
	if mode == "early-exit" {
		os.Exit(21)
	}
	if mode == "empty-stdout" {
		if os.Stdout.Close() != nil {
			os.Exit(22)
		}
		if _, err := bufio.NewReader(os.Stdin).ReadByte(); err != io.EOF {
			os.Exit(23)
		}
		os.Exit(12)
	}
	if json.NewEncoder(os.Stdout).Encode(ready) != nil {
		os.Exit(13)
	}
	input := bufio.NewReaderSize(os.Stdin, 4096)
	line, err := input.ReadSlice('\n')
	if err == io.EOF && len(line) == 0 {
		os.Exit(12)
	}
	var ack askProducerACK
	if err != nil || json.Unmarshal(line, &ack) != nil ||
		ack != (askProducerACK{Domain: ready.Domain, Nonce: ready.Nonce, Source: ready.Source,
			InputManifestSHA: ready.InputManifestSHA, ArtifactSHA: ready.ArtifactSHA,
			ArtifactIdentity: ready.ArtifactIdentity, EvidenceSHA: ready.EvidenceSHA}) {
		os.Exit(14)
	}
	if _, err := input.ReadByte(); err != io.EOF {
		os.Exit(15)
	}
	final := askProducerFinal{Ready: ready, Phase: "ack_received", ACKReceived: true}
	if mode == "wrong-final" {
		final.Ready.EvidenceSHA = digest([]byte("another evidence file"))
	}
	if json.NewEncoder(os.Stdout).Encode(final) != nil {
		os.Exit(16)
	}
	os.Exit(0)
}

type sessionTestInputs struct {
	before, after unslopCapturedInputs
	closes        int
	onClose       func()
	onAfter       func(context.Context) error
}

func (l *sessionTestInputs) Before() unslopCapturedInputs { return l.before }

func (l *sessionTestInputs) After(ctx context.Context) (unslopCapturedInputs, error) {
	if l.onAfter != nil {
		return l.after, l.onAfter(ctx)
	}
	return l.after, nil
}

func (l *sessionTestInputs) Close() error {
	l.closes++
	if l.onClose != nil {
		l.onClose()
	}
	return nil
}

type sessionTestFixture struct {
	session    *unslopWorkerSession
	inputs     *sessionTestInputs
	evidence   *fakeUpdateObject
	ready      askProducerReady
	compiler   askChildResult
	commandSHA string
	artifact   []byte
	opens      int
	pins       int
	held       bool
}

func newSessionTestFixture(t *testing.T) *sessionTestFixture {
	t.Helper()
	synthetic := syntheticUnslopCapture()
	manifest, ok := unslopCapturedManifest(synthetic.before)
	if !ok {
		t.Fatal("invalid fixed input fixture")
	}
	artifact := synthetic.raw
	evidence := &fakeUpdateObject{raw: synthetic.build.CargoStream, id: softwareIdentity{"1", "2", "3"}}
	ready := askProducerReady{
		Domain: askProducerDomain, Phase: "ready", Nonce: "0123456789abcdef0123456789abcdef",
		Source: unslopCaptureSource, InputManifestSHA: manifest,
		ArtifactSHA: digest(artifact), ArtifactBytes: len(artifact), ArtifactIdentity: softwareIdentity{"1", "4", "5"},
		EvidenceSHA: digest(evidence.raw), EvidenceBytes: len(evidence.raw), EvidenceIdentity: evidence.id,
		CompilerProcess: unslopProcessIdentity{PID: 2, Created: 3},
	}
	compiler := askChildResult{
		Started: true, Assigned: true, WaitVerified: true, Reaped: true,
		Capture: &askChildCaptureResult{NativeProcess: &askNativeProcess{PID: ready.CompilerProcess.PID, Creation: ready.CompilerProcess.Created},
			Stdout: bytes.Clone(evidence.raw), Complete: true},
	}
	f := &sessionTestFixture{
		inputs:   &sessionTestInputs{before: synthetic.before, after: synthetic.after},
		evidence: evidence, ready: ready, compiler: compiler, commandSHA: synthetic.build.CommandSHA, artifact: artifact,
	}
	f.session = &unslopWorkerSession{
		inputs: f.inputs, evidence: f.heldEvidence, pinArtifact: f.pin,
		start: func(ctx context.Context, expected askProducerExpected,
			hold func(context.Context, askNativeProcess, askProducerReady) bool) (askProducerWorkerResult, error) {
			return askOwnedUnslopProducer(ctx, []string{sessionTestWorker}, expected, hold)
		},
		expected: askProducerExpected{Nonce: ready.Nonce, Source: ready.Source, InputManifestSHA: manifest},
	}
	f.inputs.onClose = func() {
		if f.opens != 0 && !f.evidence.closed {
			t.Error("input lease closed before its evidence object")
		}
		if run := f.session.run; run != nil {
			select {
			case <-run.done:
			default:
				t.Error("input lease closed while the worker supervisor was active")
			}
		}
	}
	return f
}

func (f *sessionTestFixture) heldEvidence(_ context.Context, root askNativeProcess, _ askProducerReady) (unslopHeldCompilerEvidence, error) {
	f.opens++
	return unslopHeldCompilerEvidence{worker: root, child: f.compiler, commandSHA: f.commandSHA, stream: f.evidence}, nil
}

func (f *sessionTestFixture) pin(id softwareIdentity, use func([]byte, softwareIdentity) bool) bool {
	if id != f.ready.ArtifactIdentity || f.evidence.closed {
		return false
	}
	f.pins++
	f.held = true
	defer func() { f.held = false }()
	return use(f.artifact, id)
}

func (f *sessionTestFixture) context(t *testing.T, mode string) (context.Context, context.CancelFunc) {
	t.Helper()
	data, err := json.Marshal(f.ready)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	return context.WithValue(ctx, askChildEnvironment{}, map[string]string{
		sessionTestMode: mode, sessionTestReady: string(data),
	}), cancel
}

func (f *sessionTestFixture) access(stage func(context.Context, unslopCaptureReceipt, []byte) (unslopPendingCapture, error)) unslopCaptureAccess {
	return unslopCaptureAccess{
		begin: func(context.Context) (unslopProducerSession, error) { return f.session, nil },
		stage: stage,
	}
}

func TestUnslopSessionCaptureUsesSameWorkerFromReadyThroughCommit(t *testing.T) {
	f := newSessionTestFixture(t)
	ctx, cancel := f.context(t, "normal")
	defer cancel()
	t.Cleanup(func() { _ = f.session.Close() })
	pending := &syntheticUnslopPending{
		afterSeal: func() {
			if f.held || !f.evidence.closed || f.inputs.closes != 1 {
				t.Fatal("seal preceded artifact release or input cleanup")
			}
		},
	}
	stages := 0
	result := captureUnslopRelease(ctx, f.access(func(_ context.Context, receipt unslopCaptureReceipt, raw []byte) (unslopPendingCapture, error) {
		stages++
		if !f.held || f.evidence.closed || len(raw) != len(f.artifact) || &raw[0] != &f.artifact[0] ||
			f.session.acknowledged || receipt.ProducerAcknowledged || receipt.ProducerReaped {
			t.Fatal("stage did not use the held artifact before ACK")
		}
		select {
		case <-f.session.run.done:
			t.Fatal("worker exited before the staged ACK")
		default:
		}
		return pending, nil
	}))
	if !result.Qualified || !result.ReceiptPublished || result.Receipt == nil || !result.Receipt.ProducerAcknowledged ||
		!result.Receipt.ProducerReaped || *result.Receipt.NativeProcess != f.ready.CompilerProcess ||
		result.DataAccessGranted || result.UpdatePerformed {
		t.Fatalf("qualified synthetic receipt not published: %+v", result)
	}
	child, root := f.session.run.result.Child, f.session.ready.root
	if !askStrictJobResultComplete(child, root) || !child.ResultStdoutComplete || !child.ResultStderrComplete {
		t.Fatal("final collection did not match the root retained at Ready")
	}
	if stages != 1 || f.opens != 1 || f.pins != 1 || pending.seals != 1 || pending.commits != 1 ||
		pending.aborts != 0 || pending.closes != 1 || f.inputs.closes != 1 {
		t.Fatal("the same worker, artifact and input lease did not complete once")
	}
	t.Logf("Ready root matched final collection; Job total=%d signalled=%d; synthetic publication=1", child.CollectionTotal, child.CollectionSignalled)
}

func TestUnslopSessionCaptureRejectsUnboundEvidenceAndCompletion(t *testing.T) {
	for _, tc := range []struct {
		name          string
		reason        string
		mutate        func(*sessionTestFixture)
		mode          string
		stage         bool
		ack           bool
		unknown       bool
		cancelAtStage bool
		finalMutation func(*askProducerWorkerResult)
	}{
		{name: "manifest-mismatch", reason: "capture_producer_failed_or_uncollected", mutate: func(f *sessionTestFixture) { f.ready.InputManifestSHA = digest([]byte("different inputs")) }},
		{name: "compiler-exit", reason: "capture_producer_failed_or_uncollected", mutate: func(f *sessionTestFixture) { f.compiler.Exit = 1 }},
		{name: "compiler-generation", reason: "capture_producer_failed_or_uncollected", mutate: func(f *sessionTestFixture) { f.compiler.Capture.NativeProcess.Creation++ }},
		{name: "compiler-command", reason: "capture_producer_failed_or_uncollected", mutate: func(f *sessionTestFixture) { f.commandSHA = digest([]byte("different command")) }},
		{name: "compiler-stdout", reason: "capture_producer_failed_or_uncollected", mutate: func(f *sessionTestFixture) { f.compiler.Capture.Stdout = []byte("unrelated stdout") }},
		{name: "evidence-acquisition-failed", reason: "capture_producer_failed_or_uncollected", mutate: func(f *sessionTestFixture) {
			f.session.evidence = func(ctx context.Context, root askNativeProcess, ready askProducerReady) (unslopHeldCompilerEvidence, error) {
				held, _ := f.heldEvidence(ctx, root, ready)
				return held, errors.New("evidence acquisition did not complete")
			}
		}},
		{name: "evidence-identity", reason: "capture_producer_failed_or_uncollected", mutate: func(f *sessionTestFixture) { f.evidence.id.FileID = "99" }},
		{name: "evidence-aliases-artifact", reason: "capture_producer_failed_or_uncollected", mutate: func(f *sessionTestFixture) {
			f.evidence.id = f.ready.ArtifactIdentity
			f.ready.EvidenceIdentity = f.evidence.id
		}},
		{name: "evidence-bytes", reason: "capture_producer_failed_or_uncollected", mutate: func(f *sessionTestFixture) { f.evidence.raw[0] ^= 1 }},
		{name: "evidence-from-other-worker", reason: "capture_producer_failed_or_uncollected", mutate: func(f *sessionTestFixture) {
			f.session.evidence = func(ctx context.Context, root askNativeProcess, ready askProducerReady) (unslopHeldCompilerEvidence, error) {
				held, err := f.heldEvidence(ctx, root, ready)
				held.worker.Creation++
				return held, err
			}
		}},
		{name: "inputs-changed", reason: "capture_inputs_changed_after_build", mutate: func(f *sessionTestFixture) {
			f.inputs.after.Dependencies[0].Identity.FileID = "changed"
		}},
		{name: "protocol-stops-during-after", reason: "capture_inputs_changed_after_build", mutate: func(f *sessionTestFixture) {
			start := f.session.start
			f.session.start = func(ctx context.Context, expected askProducerExpected,
				hold func(context.Context, askNativeProcess, askProducerReady) bool) (askProducerWorkerResult, error) {
				return start(ctx, expected, func(protocol context.Context, root askNativeProcess, ready askProducerReady) bool {
					holdCtx, stop := context.WithCancel(protocol)
					defer stop()
					f.inputs.onAfter = func(afterCtx context.Context) error {
						stop()
						return afterCtx.Err()
					}
					return hold(holdCtx, root, ready)
				})
			}
		}},
		{name: "artifact-identity", reason: "capture_artifact_unqualified", mutate: func(f *sessionTestFixture) {
			f.session.pinArtifact = func(id softwareIdentity, use func([]byte, softwareIdentity) bool) bool {
				id.FileID = "99"
				return use(f.artifact, id)
			}
		}},
		{name: "artifact-bytes", reason: "capture_artifact_unqualified", mutate: func(f *sessionTestFixture) { f.artifact[0] ^= 1 }},
		{name: "early-exit", mode: "early-exit", reason: "capture_producer_failed_or_uncollected"},
		{name: "internal-protocol-stop", mode: "empty-stdout", reason: "capture_producer_failed_or_uncollected"},
		{name: "wrong-final", mode: "wrong-final", reason: "capture_producer_ack_or_exit_unverified", stage: true, ack: true},
		{name: "cancel-after-stage", reason: "unslop_cancelled", stage: true, cancelAtStage: true},
		{name: "collection-unknown", reason: "capture_cleanup_failed_preserved", stage: true, ack: true, unknown: true},
		{name: "result-from-another-generation", reason: "capture_cleanup_failed_preserved", stage: true, ack: true,
			finalMutation: func(result *askProducerWorkerResult) { result.root.Creation++ }},
		{name: "lost-started-after-ready", reason: "capture_cleanup_failed_preserved", stage: true, ack: true,
			finalMutation: func(result *askProducerWorkerResult) { result.Child.Started = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSessionTestFixture(t)
			if tc.mutate != nil {
				tc.mutate(f)
			}
			if tc.finalMutation != nil {
				start := f.session.start
				f.session.start = func(ctx context.Context, expected askProducerExpected,
					hold func(context.Context, askNativeProcess, askProducerReady) bool) (askProducerWorkerResult, error) {
					result, err := start(ctx, expected, hold)
					tc.finalMutation(&result)
					return result, err
				}
			}
			mode := tc.mode
			if mode == "" {
				mode = "normal"
			}
			ctx, cancel := f.context(t, mode)
			defer cancel()
			faults := &askStrictJobFaults{failWaitOnce: tc.unknown}
			ctx = context.WithValue(ctx, askStrictJobFaultKey{}, faults)
			t.Cleanup(func() { _ = f.session.Close() })
			pending := &syntheticUnslopPending{}
			stageCalls := 0
			result := captureUnslopRelease(ctx, f.access(func(context.Context, unslopCaptureReceipt, []byte) (unslopPendingCapture, error) {
				stageCalls++
				if tc.cancelAtStage {
					cancel()
				}
				return pending, nil
			}))
			if result.Qualified || result.ReceiptPublished || result.Receipt != nil || result.Reason != tc.reason ||
				pending.seals != 0 || pending.commits != 0 || f.session.acknowledged != tc.ack {
				t.Fatalf("unexpected capture result (ACK released=%t): %+v", f.session.acknowledged, result)
			}
			wantStage := 0
			if tc.stage {
				wantStage = 1
			}
			if stageCalls != wantStage || pending.aborts != wantStage || pending.closes != wantStage {
				t.Fatal("same pending export was not cleaned up")
			}
			if tc.unknown || tc.finalMutation != nil {
				if tc.unknown && !faults.waitFaultSeen || f.inputs.closes != 0 || f.evidence.closed ||
					!errors.Is(f.session.Close(), errSoftwareCleanupUnconfirmed) || !historyCleanupRegistryContains(f.session) {
					t.Fatal("unknown worker collection released or lost the original owners")
				}
				return
			}
			if f.inputs.closes != 1 || f.opens != 0 && !f.evidence.closed || f.session.Close() != nil || f.inputs.closes != 1 {
				t.Fatal("known-stopped worker did not release the same owners exactly once")
			}
		})
	}
}

func TestUnslopSessionRefusesUnqualifiedInputBeforeStartingWorker(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*unslopWorkerSession)
	}{
		{"wrong-source", func(s *unslopWorkerSession) { s.expected.Source = digest([]byte("other source"))[:40] }},
		{"wrong-input-manifest", func(s *unslopWorkerSession) { s.expected.InputManifestSHA = digest([]byte("other inputs")) }},
		{"missing-evidence-owner", func(s *unslopWorkerSession) { s.evidence = nil }},
		{"missing-purpose-bound-starter", func(s *unslopWorkerSession) { s.start = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSessionTestFixture(t)
			tc.mutate(f.session)
			ctx, cancel := f.context(t, "normal")
			defer cancel()
			t.Cleanup(func() { _ = f.session.Close() })
			if _, err := f.session.Build(ctx); err == nil || f.session.run != nil || f.opens != 0 || f.pins != 0 {
				t.Fatal("unqualified inputs started the worker")
			}
			if err := f.session.Close(); err != nil || f.inputs.closes != 1 {
				t.Fatal("unstarted session did not release its input lease")
			}
		})
	}
}

func TestUnslopSessionAckAndCompletionRequireAnActiveArtifact(t *testing.T) {
	f := newSessionTestFixture(t)
	ctx, cancel := f.context(t, "normal")
	defer cancel()
	t.Cleanup(func() { _ = f.session.Close() })
	if err := f.session.Acknowledge(ctx); err == nil {
		t.Fatal("ACK before starting was accepted")
	}
	before := f.session.Before()
	before.Sources[0].SHA = "caller mutation"
	if f.session.Before().Sources[0].SHA == before.Sources[0].SHA {
		t.Fatal("caller changed the retained before-input record")
	}
	built, err := f.session.Build(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(built.CargoStream, f.evidence.raw) || &built.CargoStream[0] == &f.evidence.raw[0] {
		t.Fatal("build output was not a copy of the verified held stream")
	}
	clear(built.CargoStream)
	clear(built.CargoJSON)
	if digest(f.evidence.raw) != f.ready.EvidenceSHA {
		t.Fatal("clearing the build result changed held evidence")
	}
	if _, err := f.session.Build(ctx); err == nil {
		t.Fatal("session started a second worker")
	}
	if _, err := f.session.AwaitCompletion(ctx); err == nil {
		t.Fatal("completion before ACK was accepted")
	}
	if f.session.WithArtifact(func([]byte, softwareIdentity) bool { return true }) {
		t.Fatal("artifact hold before after-input comparison was accepted")
	}
	if _, err := f.session.After(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.session.Acknowledge(ctx); err == nil {
		t.Fatal("ACK outside the artifact hold was accepted")
	}
	if !f.session.WithArtifact(func([]byte, softwareIdentity) bool {
		if err := f.session.Close(); err == nil || f.inputs.closes != 0 {
			t.Fatal("Close released an active artifact lease")
		}
		if err := f.session.Acknowledge(ctx); err != nil {
			t.Fatal(err)
		}
		if err := f.session.Acknowledge(ctx); err == nil {
			t.Fatal("duplicate ACK was accepted")
		}
		result, err := f.session.AwaitCompletion(ctx)
		return err == nil && result.ACKReceived
	}) {
		t.Fatal("the one valid artifact hold did not complete")
	}
	if _, err := f.session.AwaitCompletion(ctx); err == nil {
		t.Fatal("completion outside the artifact hold was accepted")
	}
}

//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type unslopFactoryTestLease struct {
	*sessionTestInputs
	fixture                                *sessionTestFixture
	execution                              unslopHeldExecution
	launch                                 unslopWorkerLaunch
	root                                   askNativeProcess
	worker                                 askProducerWorkerResult
	pending                                syntheticUnslopPending
	executionError                         func() error
	startFailure                           func() (askProducerWorkerResult, error)
	mode                                   string
	acquired, observations, starts, stages int
}

func syntheticFactoryRustRoots() rustToolchainRoots {
	return rustToolchainRoots{install: "X:/fixtures/installed-rustup", physical: "Y:/fixtures/physical-rustup"}
}

func syntheticFactoryRustHeld(roots rustToolchainRoots) rustToolchainHeld {
	origin := rustToolchainOrigin{
		Version: rustToolchainVersion, Host: rustToolchainHost, ManifestSHA: rustToolchainManifestSHA,
		Components: [3]rustToolchainComponent{
			{Name: "cargo", URL: rustToolchainCargoURL, ArchiveSHA: rustToolchainCargoArchiveSHA},
			{Name: "rustc", URL: rustToolchainRustcURL, ArchiveSHA: rustToolchainRustcArchiveSHA},
			{Name: "rust-std", URL: rustToolchainStdURL, ArchiveSHA: rustToolchainStdArchiveSHA},
		},
	}
	file := func(i int, id softwareIdentity) rustToolchainHeldFile {
		component := &origin.Components[i]
		raw := []byte("fixture " + component.Name)
		component.ExecutableSHA = digest(raw)
		suffix := "/toolchains/" + rustToolchainName + "/bin/" + component.Name + ".exe"
		return rustToolchainHeldFile{
			InstallPath: roots.install + suffix, PhysicalPath: roots.physical + suffix,
			Identity: id, ViaInstallIdentity: id, ACLSHA: digest([]byte("fixture-file-acl")), Raw: raw,
		}
	}
	cargo := file(0, softwareIdentity{"1", "4", "5"})
	rustc := file(1, softwareIdentity{"1", "6", "7"})
	aliasID := softwareIdentity{"2", "1", "3"}
	targetID := softwareIdentity{"1", "2", "3"}
	return rustToolchainHeld{
		Origin: origin, Cargo: cargo, Rustc: rustc, Recheck: func(context.Context) error { return nil },
		Alias: rustToolchainAlias{InstallRoot: roots.install, PhysicalRoot: roots.physical,
			AliasIdentity: aliasID, ResolvedIdentity: targetID, TargetIdentity: targetID,
			AliasACLSHA: digest([]byte("fixture-alias-acl")), TargetACLSHA: digest([]byte("fixture-root-acl"))},
	}
}

func syntheticUnslopFactoryLease(t *testing.T) *unslopFactoryTestLease {
	t.Helper()
	f := newSessionTestFixture(t)
	return &unslopFactoryTestLease{
		sessionTestInputs: f.inputs, fixture: f,
		execution: unslopHeldExecution{
			rust: syntheticFactoryRustHeld(syntheticFactoryRustRoots()), workerImage: softwareIdentity{"1", "11", "12"},
			toolchainSHA: f.inputs.before.ToolchainSHA, cargoDrive: "X:",
			windowsLink: unslopWindowsLinkInputs{
				sdkRoot: softwareIdentity{"1", "21", "22"}, linker: softwareIdentity{"1", "31", "32"},
				linkerSHA: digest([]byte("fixture linker bytes")), linkInputsSHA: digest([]byte("fixture ordered link inputs")),
				target: "x86_64-pc-windows-msvc",
			},
		},
	}
}

func (l *unslopFactoryTestLease) factory() unslopProducerFactory {
	return unslopProducerFactory{rustRoots: syntheticFactoryRustRoots(), acquire: l.acquire}
}

func (l *unslopFactoryTestLease) acquire(_ context.Context, purpose unslopToolchainPurpose, roots rustToolchainRoots) (unslopProducerFactoryLease, error) {
	l.acquired++
	if purpose != fixedUnslopToolchainPurpose() || purpose.CommandSHA != l.fixture.commandSHA || roots != syntheticFactoryRustRoots() {
		return nil, errors.New("unexpected fixed purpose")
	}
	switch l.mode {
	case "owner-unavailable":
		return nil, errors.New("private fixture failure")
	case "partial-owner", "partial-owner-close-failed":
		return l, errors.New("private partially acquired fixture")
	}
	return l, nil
}

func (l *unslopFactoryTestLease) Close() error {
	err := l.sessionTestInputs.Close()
	if l.mode == "partial-owner-close-failed" {
		return errors.New("private fixture owner close failed")
	}
	return err
}

func (l *unslopFactoryTestLease) Execution(_ context.Context, purpose unslopToolchainPurpose) (unslopHeldExecution, error) {
	l.observations++
	if purpose != fixedUnslopToolchainPurpose() {
		return unslopHeldExecution{}, errors.New("unexpected execution purpose")
	}
	if l.executionError != nil {
		if err := l.executionError(); err != nil {
			return unslopHeldExecution{}, err
		}
	}
	held := l.execution
	if l.mode == "rust-buffer-substituted-before-start" && l.observations == 2 {
		held.rust.Cargo.Raw = bytes.Clone(held.rust.Cargo.Raw)
	}
	if l.mode == "linker-changed-before-start" && l.observations == 2 {
		held.windowsLink.linker.FileID = "90"
	}
	if l.mode == "sdk-changed-before-evidence" && l.observations == 3 ||
		l.mode == "sdk-changed-before-stage" && l.observations == 4 {
		held.windowsLink.linkInputsSHA = digest([]byte("different fixture libraries"))
	}
	return held, nil
}

func (l *unslopFactoryTestLease) Start(ctx context.Context, launch unslopWorkerLaunch,
	hold func(context.Context, unslopWorkerLaunch, askNativeProcess, askProducerReady) bool) (askProducerWorkerResult, error) {
	l.starts++
	l.launch = launch
	manifest, ok := unslopCapturedManifest(l.before)
	if !ok || launch.args[0] != unslopNativeProducerFlag || !unslopHex(launch.args[1], 32) ||
		launch.args[2] != manifest || launch.args[3] != l.execution.cargoDrive ||
		launch.execution.workerImage != l.execution.workerImage || launch.execution.windowsLink != l.execution.windowsLink {
		return askProducerWorkerResult{}, errors.New("fixture received an unbound launch")
	}
	if l.startFailure != nil {
		result, err := l.startFailure()
		l.worker = result
		return result, err
	}
	ready := l.fixture.ready
	ready.Nonce = launch.args[1]
	data, err := json.Marshal(ready)
	if err != nil {
		return askProducerWorkerResult{}, err
	}
	ctx = context.WithValue(ctx, askChildEnvironment{}, map[string]string{sessionTestMode: "normal", sessionTestReady: string(data)})
	expected := askProducerExpected{Nonce: ready.Nonce, Source: ready.Source, InputManifestSHA: manifest}
	result, err := askOwnedUnslopProducer(ctx, []string{sessionTestWorker}, expected,
		func(ctx context.Context, root askNativeProcess, r askProducerReady) bool {
			l.root = root
			actual := launch
			switch l.mode {
			case "worker-arguments-mismatch":
				actual.args[2] = digest([]byte("fixture other manifest"))
			case "worker-image-mismatch":
				actual.execution.workerImage.FileID = "99"
			}
			return hold(ctx, actual, root, r)
		})
	l.worker = result
	return result, err
}

func (l *unslopFactoryTestLease) CompilerEvidence(ctx context.Context, root askNativeProcess, r askProducerReady) (unslopWorkerLaunch, unslopHeldCompilerEvidence, error) {
	actual := l.launch
	evidence, err := l.fixture.heldEvidence(ctx, root, r)
	if l.mode == "compiler-other-launch" {
		actual.args[1] = strings.Repeat("0", 32)
	}
	if l.mode == "compiler-other-worker" {
		evidence.worker.Creation++
	}
	return actual, evidence, err
}

func (l *unslopFactoryTestLease) WithArtifact(id softwareIdentity, use func([]byte, softwareIdentity) bool) bool {
	return l.fixture.pin(id, use)
}

func (l *unslopFactoryTestLease) Stage(_ context.Context, r unslopCaptureReceipt, raw []byte) (unslopPendingCapture, error) {
	l.stages++
	if !l.fixture.held || l.fixture.evidence.closed || r.InputManifestSHA != l.launch.args[2] ||
		r.ProducerAcknowledged || r.ProducerReaped || len(raw) != len(l.fixture.artifact) || &raw[0] != &l.fixture.artifact[0] {
		return nil, errors.New("fixture stage did not receive the same held artifact before ACK")
	}
	return &l.pending, nil
}

func TestUnslopFactoryNormalCLIReportsMissingContinuingOwner(t *testing.T) {
	t.Setenv("RUSTUP_HOME", syntheticFactoryRustRoots().install)
	var out bytes.Buffer
	code := run([]string{"--capture-unslop-release"}, &out, func() softwareObservation {
		t.Fatal("missing owner led to a software read")
		return softwareObservation{}
	})
	var result unslopCaptureResult
	if code != 1 || json.Unmarshal(out.Bytes(), &result) != nil ||
		result.Reason != "capture_owner_unavailable" || result.Qualified || result.ReceiptPublished || result.Receipt != nil ||
		result.DataAccessGranted || result.UpdatePerformed {
		t.Fatalf("unexpected no-owner CLI result: code=%d, %s", code, out.String())
	}
	out.Reset()
	if code := run([]string{"--capture-unslop-release", "--rustup-home", syntheticFactoryRustRoots().install}, &out, nil); code != 2 || out.Len() != 0 {
		t.Fatal("additional CLI argument reached capture")
	}
	out.Reset()
	if code := run([]string{unslopNativeProducerFlag}, &out, nil); code != 2 {
		t.Fatal("uninstalled worker was accepted by the CLI")
	}
}

func TestUnslopFactoryPassesSameHeldInputsThroughCapture(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	l := syntheticUnslopFactoryLease(t)
	var out bytes.Buffer
	factory := l.factory()
	code := runUnslopPurpose(ctx, []string{"--capture-unslop-release"}, &out, unslopPurposeRuntime{captureFactory: &factory})
	var r unslopCaptureResult
	if code != 0 || json.Unmarshal(out.Bytes(), &r) != nil || !r.Qualified || !r.ReceiptPublished || r.Receipt == nil {
		t.Fatalf("fixture capture did not complete: code=%d %s", code, out.String())
	}
	if l.acquired != 1 || l.observations != 4 || l.starts != 1 || l.fixture.opens != 1 || l.stages != 1 ||
		l.closes != 1 || !l.fixture.evidence.closed || l.pending.commits != 1 || l.pending.closes != 1 || l.pending.aborts != 0 ||
		r.Receipt.InputManifestSHA != l.launch.args[2] || r.Receipt.NativeProcess == nil ||
		*r.Receipt.NativeProcess != l.fixture.ready.CompilerProcess || r.DataAccessGranted || r.UpdatePerformed {
		t.Fatal("fixture did not use the same retained inputs and evidence")
	}
	if !l.worker.ACKReceived || l.worker.root != l.root || !askStrictJobResultComplete(l.worker.Child, l.root) {
		t.Fatal("test-only worker did not complete the exact native Job")
	}
	t.Logf("owner lease, exact argv, Ready and evidence matched; Job total=%d signalled=%d; synthetic publication=1",
		l.worker.Child.CollectionTotal, l.worker.Child.CollectionSignalled)
}

func TestUnslopFactoryRetainsLeaseWhenJobCollectionCannotBeConfirmed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	faults := &askStrictJobFaults{failWaitOnce: true}
	ctx = context.WithValue(ctx, askStrictJobFaultKey{}, faults)
	l := syntheticUnslopFactoryLease(t)
	result := captureUnslopWithFactory(ctx, l.factory())
	if result.Reason != "capture_cleanup_failed_preserved" || result.Qualified || result.ReceiptPublished ||
		!faults.waitFaultSeen || l.worker.Child.Reaped || l.stages != 1 || l.closes != 0 || l.fixture.evidence.closed ||
		l.pending.aborts != 1 || l.pending.closes != 1 || l.pending.commits != 0 {
		t.Fatalf("unconfirmed collection released resources or published: %+v", result)
	}
}

func TestUnslopFactoryRejectsCancelledOrUnboundedRequestBeforeOpeningOwner(t *testing.T) {
	for _, tc := range []struct {
		cancelled bool
		reason    string
	}{
		{true, "unslop_cancelled"},
		{false, "capture_worker_launch_unqualified"},
	} {
		ctx := context.Background()
		if tc.cancelled {
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			cancel()
		}
		result := captureUnslopWithFactory(ctx, unslopProducerFactory{
			rustRoots: syntheticFactoryRustRoots(),
			acquire: func(context.Context, unslopToolchainPurpose, rustToolchainRoots) (unslopProducerFactoryLease, error) {
				t.Fatal("owner acquisition was called for a cancelled or unbounded request")
				return nil, nil
			},
		})
		if result.Reason != tc.reason || result.Qualified || result.ReceiptPublished {
			t.Fatalf("unexpected start result: %+v", result)
		}
	}
}

func TestUnslopFactoryRejectsInvalidConfiguredRustRootsBeforeAcquisition(t *testing.T) {
	for _, tc := range []struct {
		name  string
		roots rustToolchainRoots
	}{
		{"missing-install-root", rustToolchainRoots{physical: "Y:/fixtures/physical-rustup"}},
		{"missing-physical-root", rustToolchainRoots{install: "X:/fixtures/installed-rustup"}},
		{"relative-root", rustToolchainRoots{"fixtures/installed-rustup", "Y:/fixtures/physical-rustup"}},
		{"noncanonical-root", rustToolchainRoots{"X:/fixtures/../installed-rustup", "Y:/fixtures/physical-rustup"}},
		{"same-root", rustToolchainRoots{"X:/fixtures/rustup", "x:/fixtures/RUSTUP"}},
		{"remote-root", rustToolchainRoots{"//fixture-server/share/rustup", "Y:/fixtures/physical-rustup"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			result := captureUnslopWithFactory(ctx, unslopProducerFactory{
				rustRoots: tc.roots,
				acquire: func(context.Context, unslopToolchainPurpose, rustToolchainRoots) (unslopProducerFactoryLease, error) {
					t.Fatal("invalid root configuration reached acquisition")
					return nil, nil
				},
			})
			if result.Reason != "capture_rust_toolchain_unqualified" || result.Qualified || result.ReceiptPublished {
				t.Fatalf("invalid rust roots accepted: %+v", result)
			}
		})
	}
}

func TestUnslopFactoryPreservesCheckCleanupBeforeWorkerStarts(t *testing.T) {
	for _, check := range []string{"execution", "rust-recheck"} {
		for _, tc := range []struct {
			name           string
			cancelContext  bool
			returnNil      bool
			cause          error
			attemptCleanup bool
			unconfirmed    bool
			wantCancelled  bool
			prelaunch      bool
		}{
			{name: "cancel-with-cleanup-failure", cancelContext: true, cause: context.Canceled, attemptCleanup: true, unconfirmed: true, wantCancelled: true},
			{name: "cancel-with-confirmed-cleanup", cancelContext: true, cause: context.Canceled, attemptCleanup: true, wantCancelled: true},
			{name: "cancel-with-cleanup-in-operation-error", cancelContext: true, attemptCleanup: true, unconfirmed: true, wantCancelled: true},
			{name: "returned-cancel-with-cleanup-failure", cause: context.Canceled, attemptCleanup: true, unconfirmed: true, wantCancelled: true},
			{name: "cancel-only", cancelContext: true, returnNil: true, wantCancelled: true},
			{name: "ordinary-failure"},
			{name: "ordinary-failure-with-cleanup", attemptCleanup: true, unconfirmed: true},
			{name: "prelaunch-returned-cancel-with-cleanup", prelaunch: true, cause: context.Canceled, attemptCleanup: true, unconfirmed: true, wantCancelled: true},
			{name: "prelaunch-context-cancel-with-cleanup", prelaunch: true, cancelContext: true, cause: context.Canceled, attemptCleanup: true, unconfirmed: true, wantCancelled: true},
			{name: "prelaunch-ordinary-failure-with-cleanup", prelaunch: true, attemptCleanup: true, unconfirmed: true},
			{name: "prelaunch-ordinary-failure", prelaunch: true},
		} {
			t.Run(check+"/"+tc.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				lease := syntheticUnslopFactoryLease(t)
				var order []int
				one := &historyCleanupTestCloser{id: 1, order: &order}
				two := &historyCleanupTestCloser{id: 2, order: &order, fail: tc.unconfirmed}
				wantChecks := 1
				if tc.prelaunch {
					wantChecks = 2
				}
				checks := 0
				fail := func() error {
					checks++
					if checks != wantChecks {
						return nil
					}
					if tc.cancelContext {
						cancel()
					}
					if tc.returnNil {
						return nil
					}
					err := errors.Join(tc.cause, errors.New(captureCleanupPrivateDetail))
					if tc.attemptCleanup {
						err = finishSoftwareAcquisition(err, one, two)
					}
					return err
				}
				rechecks := 0
				lease.execution.rust.Recheck = func(context.Context) error {
					rechecks++
					if check == "rust-recheck" {
						return fail()
					}
					return nil
				}
				if check == "execution" {
					lease.executionError = fail
				}

				factory := lease.factory()
				var out bytes.Buffer
				code := runUnslopPurpose(ctx, []string{"--capture-unslop-release"}, &out, unslopPurposeRuntime{captureFactory: &factory})
				if bytes.Contains(out.Bytes(), []byte(captureCleanupPrivateDetail)) {
					t.Fatal("private observation error reached JSON")
				}
				var result captureCleanupTestResult
				if err := json.Unmarshal(out.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
				wantReason := "capture_owner_inputs_unqualified"
				wantRechecks := wantChecks - 1
				if check == "rust-recheck" {
					wantReason = "capture_rust_toolchain_unqualified"
					wantRechecks = wantChecks
				}
				if tc.prelaunch {
					wantReason = "capture_producer_failed_or_uncollected"
				}
				if tc.cancelContext || (!tc.prelaunch && tc.wantCancelled) {
					wantReason = "unslop_cancelled"
				}
				if code != 1 || result.Reason != wantReason || result.Cancelled != tc.wantCancelled ||
					result.Qualified || result.ReceiptPublished || result.Receipt != nil {
					t.Errorf("unexpected check result: exit=%d reason=%q cancelled=%t published=%t",
						code, result.Reason, result.Cancelled, result.ReceiptPublished)
				}
				if (ctx.Err() != nil) != tc.cancelContext {
					t.Fatal("test did not preserve the requested outer context state")
				}
				if checks != wantChecks || lease.acquired != 1 || lease.observations != wantChecks || rechecks != wantRechecks ||
					lease.starts != 0 || lease.fixture.opens != 0 || lease.stages != 0 || lease.closes != 1 {
					t.Fatal("failed check advanced capture or did not close the input lease once")
				}
				if !tc.attemptCleanup {
					if result.Cleanup != nil || one.calls != 0 || two.calls != 0 {
						t.Fatal("reported cleanup without a cleanup attempt")
					}
					return
				}
				if one.calls != 1 || two.calls != 1 || historyCleanupRegistryContains(two) != tc.unconfirmed {
					t.Fatal("partial cleanup did not attempt both closes and retain the unconfirmed owner")
				}
				unconfirmed := 0
				if tc.unconfirmed {
					unconfirmed = 1
				}
				want := captureCleanupTestFacts{BeginCleanupAttempted: 2, BeginCleanupUnconfirmed: unconfirmed, BeginCleanupFailed: tc.unconfirmed}
				if tc.prelaunch {
					want = captureCleanupTestFacts{PrelaunchCleanupAttempted: 2, PrelaunchCleanupUnconfirmed: unconfirmed, PrelaunchCleanupFailed: tc.unconfirmed}
				}
				if result.Cleanup == nil || *result.Cleanup != want {
					t.Fatalf("cleanup=%+v, want %+v", result.Cleanup, want)
				}
			})
		}
	}
}

func TestUnslopFactoryPreservesStartCleanupBeforeWorkerStarts(t *testing.T) {
	for _, tc := range []struct {
		name, reason              string
		cancelStart, cancelCaller bool
		started, wantCancelled    bool
	}{
		{name: "ordinary-failure", reason: "capture_producer_failed_or_uncollected"},
		{name: "start-cancelled", reason: "capture_producer_failed_or_uncollected", cancelStart: true, wantCancelled: true},
		{name: "caller-also-cancelled", reason: "unslop_cancelled", cancelStart: true, cancelCaller: true, wantCancelled: true},
		{name: "started-but-uncollected", reason: "capture_cleanup_failed_preserved", cancelStart: true, started: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			lease := syntheticUnslopFactoryLease(t)
			rechecks := 0
			lease.execution.rust.Recheck = func(context.Context) error {
				rechecks++
				return nil
			}
			var order []int
			first := &historyCleanupTestCloser{id: 1, order: &order}
			second := &historyCleanupTestCloser{id: 2, order: &order, fail: true}
			lease.startFailure = func() (askProducerWorkerResult, error) {
				if tc.cancelCaller {
					cancel()
				}
				cause := errors.New(captureCleanupPrivateDetail)
				if tc.cancelStart {
					cause = errors.Join(cause, context.Canceled)
				}
				var worker askProducerWorkerResult
				worker.Child.Started = tc.started
				return worker, finishSoftwareAcquisition(cause, first, second)
			}

			factory := lease.factory()
			var out bytes.Buffer
			code := runUnslopPurpose(ctx, []string{"--capture-unslop-release"}, &out, unslopPurposeRuntime{captureFactory: &factory})
			if bytes.Contains(out.Bytes(), []byte(captureCleanupPrivateDetail)) ||
				bytes.Contains(out.Bytes(), []byte("private cleanup detail")) {
				t.Fatal("private Start or Close error reached JSON")
			}
			var result captureCleanupTestResult
			if err := json.Unmarshal(out.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if code != 1 || result.Reason != tc.reason || result.Cancelled != tc.wantCancelled ||
				result.Qualified || result.ReceiptPublished || result.Receipt != nil {
				t.Errorf("unexpected Start result: exit=%d reason=%q cancelled=%t published=%t",
					code, result.Reason, result.Cancelled, result.ReceiptPublished)
			}
			if (ctx.Err() != nil) != tc.cancelCaller {
				t.Fatal("test did not preserve the requested caller context state")
			}
			if lease.acquired != 1 || lease.observations != 2 || rechecks != 2 || lease.starts != 1 ||
				lease.worker.Child.Started != tc.started || lease.worker.ACKReceived || lease.fixture.opens != 0 ||
				lease.stages != 0 || lease.pending.commits != 0 || lease.pending.published {
				t.Fatal("failed Start changed worker, evidence, staging or publication state")
			}
			if first.calls != 1 || second.calls != 1 || !historyCleanupRegistryContains(second) {
				t.Fatal("Start did not attempt both closes and retain the unconfirmed owner")
			}
			want := captureCleanupTestFacts{PrelaunchCleanupAttempted: 2, PrelaunchCleanupUnconfirmed: 1, PrelaunchCleanupFailed: true}
			if tc.started {
				want = captureCleanupTestFacts{InputCloseFailed: true}
				if lease.closes != 0 {
					t.Fatal("uncollected worker's input lease was closed")
				}
			} else if lease.closes != 1 {
				t.Fatal("failed Start did not close the input lease once")
			}
			if result.Cleanup == nil || *result.Cleanup != want {
				t.Fatalf("cleanup=%+v, want %+v", result.Cleanup, want)
			}
		})
	}
}

func TestUnslopFactoryKeepsPublishedReceiptFactDuringCancellationAndCleanupFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	lease := syntheticUnslopFactoryLease(t)
	lease.pending.afterPublication = cancel
	lease.pending.fault = "export_close_failed"

	factory := lease.factory()
	var out bytes.Buffer
	code := runUnslopPurpose(ctx, []string{"--capture-unslop-release"}, &out, unslopPurposeRuntime{captureFactory: &factory})
	var result captureCleanupTestResult
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	want := captureCleanupTestFacts{PendingCloseFailed: true}
	if code != 1 || result.Reason != "capture_export_close_failed" || !result.Cancelled ||
		!result.ReceiptPublished || result.Qualified || result.Receipt != nil ||
		result.Cleanup == nil || *result.Cleanup != want {
		t.Fatalf("published result was overwritten: exit=%d result=%+v", code, result)
	}
	if !lease.pending.published || lease.pending.commits != 1 || lease.pending.aborts != 0 ||
		lease.pending.closes != 1 || lease.closes != 1 || !lease.worker.ACKReceived {
		t.Fatal("cancelled published capture changed publication or cleanup")
	}
}

func TestUnslopFactoryStopsBeforeACKWhenAdmissionOrEvidenceChanges(t *testing.T) {
	for _, tc := range []struct {
		name, reason     string
		starts, evidence int
		mutate           func(*unslopFactoryTestLease)
	}{
		{name: "owner-unavailable", reason: "capture_owner_unavailable"},
		{name: "partial-owner", reason: "capture_owner_unavailable"},
		{name: "partial-owner-close-failed", reason: "capture_cleanup_failed_preserved"},
		{name: "source-mismatch", reason: "capture_owner_inputs_unqualified", mutate: func(l *unslopFactoryTestLease) { l.before.Source = strings.Repeat("a", 40) }},
		{name: "other-toolchain-manifest", reason: "capture_rust_toolchain_unqualified", mutate: func(l *unslopFactoryTestLease) {
			l.execution.toolchainSHA = digest([]byte("wrong captured toolchain"))
		}},
		{name: "other-install-root-and-consistent-files", reason: "capture_rust_toolchain_unqualified", mutate: func(l *unslopFactoryTestLease) {
			roots := syntheticFactoryRustRoots()
			roots.install = "X:/other-fixture/installed-rustup"
			l.execution.rust = syntheticFactoryRustHeld(roots)
		}},
		{name: "other-physical-root-and-consistent-files", reason: "capture_rust_toolchain_unqualified", mutate: func(l *unslopFactoryTestLease) {
			roots := syntheticFactoryRustRoots()
			roots.physical = "Y:/other-fixture/physical-rustup"
			l.execution.rust = syntheticFactoryRustHeld(roots)
		}},
		{name: "forged-held-file-path", reason: "capture_rust_toolchain_unqualified", mutate: func(l *unslopFactoryTestLease) {
			l.execution.rust.Cargo.PhysicalPath = strings.Replace(l.execution.rust.Cargo.PhysicalPath, "/cargo.exe", "/cargo-copy.exe", 1)
		}},
		{name: "forged-junction-target", reason: "capture_rust_toolchain_unqualified", mutate: func(l *unslopFactoryTestLease) {
			l.execution.rust.Alias.ResolvedIdentity.FileID = "99"
		}},
		{name: "forged-held-file-identity", reason: "capture_rust_toolchain_unqualified", mutate: func(l *unslopFactoryTestLease) {
			l.execution.rust.Rustc.ViaInstallIdentity.FileID = "99"
		}},
		{name: "forged-cargo-origin", reason: "capture_rust_toolchain_unqualified", mutate: func(l *unslopFactoryTestLease) {
			l.execution.rust.Origin.Components[0].ArchiveSHA = digest([]byte("unapproved Cargo origin"))
		}},
		{name: "rust-content-mismatch", reason: "capture_rust_toolchain_unqualified", mutate: func(l *unslopFactoryTestLease) { l.execution.rust.Cargo.Raw[0] ^= 1 }},
		{name: "rust-recheck-fails", reason: "capture_rust_toolchain_unqualified", mutate: func(l *unslopFactoryTestLease) {
			l.execution.rust.Recheck = func(context.Context) error { return errors.New("fixture held files not current") }
		}},
		{name: "sdk-missing", reason: "capture_windows_link_inputs_unqualified", mutate: func(l *unslopFactoryTestLease) { l.execution.windowsLink.sdkRoot = softwareIdentity{} }},
		{name: "sdk-and-linker-alias", reason: "capture_windows_link_inputs_unqualified", mutate: func(l *unslopFactoryTestLease) {
			l.execution.windowsLink.linker = l.execution.windowsLink.sdkRoot
		}},
		{name: "linker-missing", reason: "capture_windows_link_inputs_unqualified", mutate: func(l *unslopFactoryTestLease) { l.execution.windowsLink.linker = softwareIdentity{} }},
		{name: "link-inputs-missing", reason: "capture_windows_link_inputs_unqualified", mutate: func(l *unslopFactoryTestLease) { l.execution.windowsLink.linkInputsSHA = "" }},
		{name: "wrong-link-target", reason: "capture_windows_link_inputs_unqualified", mutate: func(l *unslopFactoryTestLease) { l.execution.windowsLink.target = "aarch64-pc-windows-msvc" }},
		{name: "worker-image-missing", reason: "capture_worker_launch_unqualified", mutate: func(l *unslopFactoryTestLease) { l.execution.workerImage = softwareIdentity{} }},
		{name: "worker-aliases-linker", reason: "capture_worker_launch_unqualified", mutate: func(l *unslopFactoryTestLease) {
			l.execution.workerImage = l.execution.windowsLink.linker
		}},
		{name: "invalid-cargo-drive", reason: "capture_worker_launch_unqualified", mutate: func(l *unslopFactoryTestLease) { l.execution.cargoDrive = "C:" }},
		{name: "rust-buffer-substituted-before-start", reason: "capture_producer_failed_or_uncollected"},
		{name: "linker-changed-before-start", reason: "capture_producer_failed_or_uncollected"},
		{name: "sdk-changed-before-evidence", reason: "capture_producer_failed_or_uncollected", starts: 1},
		{name: "sdk-changed-before-stage", reason: "capture_artifact_unqualified", starts: 1, evidence: 1},
		{name: "worker-arguments-mismatch", reason: "capture_producer_failed_or_uncollected", starts: 1},
		{name: "worker-image-mismatch", reason: "capture_producer_failed_or_uncollected", starts: 1},
		{name: "compiler-other-launch", reason: "capture_producer_failed_or_uncollected", starts: 1, evidence: 1},
		{name: "compiler-other-worker", reason: "capture_producer_failed_or_uncollected", starts: 1, evidence: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			l := syntheticUnslopFactoryLease(t)
			l.mode = tc.name
			if tc.mutate != nil {
				tc.mutate(l)
			}
			result := captureUnslopWithFactory(ctx, l.factory())
			if result.Qualified || result.ReceiptPublished || result.Receipt != nil || result.Reason != tc.reason ||
				l.starts != tc.starts || l.fixture.opens != tc.evidence || l.stages != 0 || l.worker.ACKReceived {
				t.Fatalf("unexpected result: %+v; starts=%d evidence=%d stage=%d", result, l.starts, l.fixture.opens, l.stages)
			}
			wantClose := 1
			if tc.name == "owner-unavailable" {
				wantClose = 0
			}
			if l.closes != wantClose || l.fixture.evidence.closed != (tc.evidence != 0) {
				t.Fatal("rejected attempt did not close its actual acquired lease")
			}
			if tc.name == "partial-owner-close-failed" && !historyCleanupRegistryContains(l) {
				t.Fatal("unconfirmed close lost the original owner")
			}
		})
	}
}

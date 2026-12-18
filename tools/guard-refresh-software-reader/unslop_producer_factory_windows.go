//go:build windows

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
)

const unslopNativeProducerFlag = "--unslop-native-build-worker"

var (
	errUnslopCaptureOwnerUnavailable = errors.New("capture_owner_unavailable")
	errUnslopFactoryInputs           = errors.New("capture_owner_inputs_unqualified")
	errUnslopFactoryToolchain        = errors.New("capture_rust_toolchain_unqualified")
	errUnslopFactoryWindowsLink      = errors.New("capture_windows_link_inputs_unqualified")
	errUnslopFactoryLaunch           = errors.New("capture_worker_launch_unqualified")
)

// These values compare observations made by the owner of the actual held
// SDK tree, linker and ordered link inputs. They do not qualify an installation.
type unslopWindowsLinkInputs struct {
	sdkRoot, linker          softwareIdentity
	linkerSHA, linkInputsSHA string
	target                   string
}

// Observed by the same owner from the retained objects and Cargo drive.
type unslopHeldExecution struct {
	rust         rustToolchainHeld
	windowsLink  unslopWindowsLinkInputs
	workerImage  softwareIdentity
	toolchainSHA string
	cargoDrive   string
}

type unslopExecutionBinding struct {
	rust         unslopRustToolchainBinding
	windowsLink  unslopWindowsLinkInputs
	workerImage  softwareIdentity
	toolchainSHA string
	cargoDrive   string
}

type unslopExecutionObservation struct {
	binding     unslopExecutionBinding
	rustBuffers [2]*byte
}

type unslopWorkerLaunch struct {
	execution unslopExecutionBinding
	args      [4]string
}

// The normal purpose issuer hands over a single owned lease. Its methods
// recheck held objects and report observations of the exact worker attempt.
// The pending export owns its own handles by the time Stage returns.
type unslopProducerFactoryLease interface {
	unslopProducerInputs
	Execution(context.Context, unslopToolchainPurpose) (unslopHeldExecution, error)
	Start(context.Context, unslopWorkerLaunch, func(context.Context, unslopWorkerLaunch, askNativeProcess, askProducerReady) bool) (askProducerWorkerResult, error)
	CompilerEvidence(context.Context, askNativeProcess, askProducerReady) (unslopWorkerLaunch, unslopHeldCompilerEvidence, error)
	WithArtifact(softwareIdentity, func([]byte, softwareIdentity) bool) bool
	Stage(context.Context, unslopCaptureReceipt, []byte) (unslopPendingCapture, error)
}

// The installed purpose issuer supplies the fixed roots with the acquisition
// function. Use that same pair to acquire and check the held Rust files.
type unslopProducerFactory struct {
	rustRoots rustToolchainRoots
	acquire   func(context.Context, unslopToolchainPurpose, rustToolchainRoots) (unslopProducerFactoryLease, error)
}

// A continuing owner has not installed a production factory yet.
func normalUnslopProducerFactory() *unslopProducerFactory {
	return &unslopProducerFactory{}
}

// Keep the public classification fixed while making the cleanup report available.
type unslopFactoryCheckError struct {
	reason error
	cause  error
}

func (e *unslopFactoryCheckError) Error() string { return e.reason.Error() }

func (e *unslopFactoryCheckError) Unwrap() []error { return []error{e.reason, e.cause} }

type unslopPrelaunchError struct{ cause error }

func (e *unslopPrelaunchError) Error() string { return errUnslopFactoryLaunch.Error() }

func (e *unslopPrelaunchError) Unwrap() error { return e.cause }

func observeUnslopExecution(ctx context.Context, lease unslopProducerFactoryLease, purpose unslopToolchainPurpose, inputs unslopCapturedInputs, roots rustToolchainRoots) (unslopExecutionObservation, error) {
	if err := ctx.Err(); err != nil {
		return unslopExecutionObservation{}, err
	}
	held, err := lease.Execution(ctx, purpose)
	if cancelled := ctx.Err(); cancelled != nil {
		// Begin uses the returned error to report cleanup separately from cancellation.
		return unslopExecutionObservation{}, errors.Join(cancelled, err)
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return unslopExecutionObservation{}, err
		}
		reason := errUnslopFactoryInputs
		for _, candidate := range []error{errUnslopFactoryToolchain, errUnslopFactoryWindowsLink, errUnslopFactoryLaunch} {
			if errors.Is(err, candidate) {
				reason = candidate
				break
			}
		}
		return unslopExecutionObservation{}, &unslopFactoryCheckError{reason: reason, cause: err}
	}
	if !roots.matches(held.rust.Alias) || held.rust.Recheck == nil {
		return unslopExecutionObservation{}, errUnslopFactoryToolchain
	}
	err = held.rust.Recheck(ctx)
	if cancelled := ctx.Err(); cancelled != nil {
		return unslopExecutionObservation{}, errors.Join(cancelled, err)
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return unslopExecutionObservation{}, err
		}
		return unslopExecutionObservation{}, &unslopFactoryCheckError{reason: errUnslopFactoryToolchain, cause: err}
	}
	rust, valid := bindUnslopRustToolchain(purpose, held.rust, roots)
	if !valid || !rustToolchainSHA(held.toolchainSHA) || held.toolchainSHA != inputs.ToolchainSHA {
		return unslopExecutionObservation{}, errUnslopFactoryToolchain
	}
	link := held.windowsLink
	if link.target != purpose.Target || !rustToolchainIdentity(link.sdkRoot) ||
		!rustToolchainIdentity(link.linker) || link.sdkRoot == link.linker ||
		!rustToolchainSHA(link.linkerSHA) || !rustToolchainSHA(link.linkInputsSHA) {
		return unslopExecutionObservation{}, errUnslopFactoryWindowsLink
	}
	drive := held.cargoDrive
	if !rustToolchainIdentity(held.workerImage) || held.workerImage == link.linker ||
		held.workerImage == held.rust.Cargo.Identity || held.workerImage == held.rust.Rustc.Identity || len(drive) != 2 ||
		drive[0] < 'P' || drive[0] > 'Z' || drive[1] != ':' {
		return unslopExecutionObservation{}, errUnslopFactoryLaunch
	}
	return unslopExecutionObservation{
		binding: unslopExecutionBinding{
			rust: rust, windowsLink: link, workerImage: held.workerImage,
			toolchainSHA: held.toolchainSHA, cargoDrive: drive,
		},
		rustBuffers: [2]*byte{&held.rust.Cargo.Raw[0], &held.rust.Rustc.Raw[0]},
	}, nil
}

func openUnslopFactorySession(ctx context.Context, purpose unslopToolchainPurpose, lease unslopProducerFactoryLease, roots rustToolchainRoots) (*unslopWorkerSession, error) {
	session := &unslopWorkerSession{inputs: lease}
	inputs := session.Before()
	manifest, valid := unslopCapturedManifest(inputs)
	if !valid {
		return session, errUnslopFactoryInputs
	}
	initial, err := observeUnslopExecution(ctx, lease, purpose, inputs, roots)
	if err != nil {
		return session, err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return session, errUnslopFactoryLaunch
	}
	expected := askProducerExpected{Nonce: hex.EncodeToString(nonce[:]), Source: purpose.Source, InputManifestSHA: manifest}
	launch := unslopWorkerLaunch{
		execution: initial.binding,
		args:      [4]string{unslopNativeProducerFlag, expected.Nonce, manifest, initial.binding.cargoDrive},
	}
	session.expected = expected
	session.start = func(ctx context.Context, wanted askProducerExpected, hold func(context.Context, askNativeProcess, askProducerReady) bool) (askProducerWorkerResult, error) {
		current, err := observeUnslopExecution(ctx, lease, purpose, inputs, roots)
		if err != nil {
			return askProducerWorkerResult{}, &unslopPrelaunchError{cause: err}
		}
		if current != initial || wanted != expected || ctx.Err() != nil {
			return askProducerWorkerResult{}, errUnslopFactoryLaunch
		}
		worker, err := lease.Start(ctx, launch, func(ctx context.Context, actual unslopWorkerLaunch, root askNativeProcess, ready askProducerReady) bool {
			return actual == launch && hold(ctx, root, ready)
		})
		if err != nil && !worker.Child.Started && worker.root == (askNativeProcess{}) {
			return worker, &unslopPrelaunchError{cause: err}
		}
		return worker, err
	}
	session.evidence = func(ctx context.Context, root askNativeProcess, ready askProducerReady) (unslopHeldCompilerEvidence, error) {
		current, err := observeUnslopExecution(ctx, lease, purpose, inputs, roots)
		if err != nil || current != initial {
			return unslopHeldCompilerEvidence{}, errUnslopFactoryLaunch
		}
		actual, evidence, err := lease.CompilerEvidence(ctx, root, ready)
		if err != nil {
			return evidence, err
		}
		if actual != launch {
			return evidence, errUnslopFactoryLaunch
		}
		return evidence, nil
	}
	session.pinArtifact = func(id softwareIdentity, use func([]byte, softwareIdentity) bool) bool {
		current, err := observeUnslopExecution(session.ready.ctx, lease, purpose, inputs, roots)
		return err == nil && current == initial && lease.WithArtifact(id, use)
	}
	return session, nil
}

func captureUnslopWithFactory(ctx context.Context, factory unslopProducerFactory) unslopCaptureResult {
	var lease unslopProducerFactoryLease
	var session *unslopWorkerSession
	var stopped error
	access := unslopCaptureAccess{
		begin: func(ctx context.Context) (unslopProducerSession, error) {
			if _, bounded := ctx.Deadline(); !bounded {
				stopped = errUnslopFactoryLaunch
				return nil, stopped
			}
			if factory.acquire == nil {
				stopped = errUnslopCaptureOwnerUnavailable
				return nil, stopped
			}
			if !factory.rustRoots.valid() {
				stopped = errUnslopFactoryToolchain
				return nil, stopped
			}
			purpose := fixedUnslopToolchainPurpose()
			found, err := factory.acquire(ctx, purpose, factory.rustRoots)
			if found == nil {
				stopped = errUnslopCaptureOwnerUnavailable
				if err != nil {
					return nil, err
				}
				return nil, stopped
			}
			lease = found
			if err != nil {
				stopped = errUnslopCaptureOwnerUnavailable
				return &unslopWorkerSession{inputs: found}, err
			}
			session, err = openUnslopFactorySession(ctx, purpose, found, factory.rustRoots)
			stopped = err
			return session, err
		},
		stage: func(ctx context.Context, r unslopCaptureReceipt, raw []byte) (unslopPendingCapture, error) {
			if session == nil || !session.artifactHeld || r.InputManifestSHA != session.expected.InputManifestSHA {
				return nil, errUnslopFactoryInputs
			}
			return lease.Stage(ctx, r, raw)
		},
	}
	result := captureUnslopRelease(ctx, access)
	if session != nil && session.run != nil {
		observeUnslopPrelaunchFailure(&result, session.run)
	}
	if result.Reason == "missing_producer_provenance" && stopped != nil {
		result.Reason = stopped.Error()
	}
	return result
}

func observeUnslopPrelaunchFailure(result *unslopCaptureResult, run *unslopProducerRun) {
	// Input Close already waits for the supervisor. Read its result only if
	// it finished, including when Build returned early on outer cancellation.
	select {
	case <-run.done:
	default:
		return
	}
	var prelaunch *unslopPrelaunchError
	if !errors.As(run.err, &prelaunch) {
		return
	}
	report := softwareCleanupFacts(prelaunch)
	result.Cleanup.PrelaunchCleanupAttempted = report.Attempted
	result.Cleanup.PrelaunchCleanupUnconfirmed = report.Failed
	result.Cleanup.PrelaunchCleanupFailed = report.Failed > 0 || errors.Is(prelaunch, errSoftwareCleanupUnconfirmed)
	// Record cancellation before launch without changing the controller's reason.
	result.Cancelled = result.Cancelled || errors.Is(prelaunch, context.Canceled) || errors.Is(prelaunch, context.DeadlineExceeded)
}

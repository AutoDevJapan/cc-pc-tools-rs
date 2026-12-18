//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"time"
)

var errUnslopProducerSession = errors.New("capture_worker_session_unqualified")

// The purpose owner supplies these resources after admitting the source and
// toolchain. The lease must own the snapshot, SDK and toolchain it uses.
type unslopProducerInputs interface {
	Before() unslopCapturedInputs
	After(context.Context) (unslopCapturedInputs, error)
	io.Closer
}

// A capture from the admitted compiler invocation, correlated by its owner
// to the worker that supplied Ready.
type unslopHeldCompilerEvidence struct {
	worker     askNativeProcess
	child      askChildResult
	commandSHA string
	stream     updateObject
}

type unslopProducerStart func(
	context.Context, askProducerExpected, func(context.Context, askNativeProcess, askProducerReady) bool,
) (askProducerWorkerResult, error)

type unslopProducerReadyObservation struct {
	root  askNativeProcess
	frame askProducerReady
	ctx   context.Context
}

type unslopProducerRun struct {
	ready  chan unslopProducerReadyObservation
	ack    chan context.Context
	done   chan struct{}
	cancel context.CancelFunc
	result askProducerWorkerResult
	err    error
}

// The capture controller calls the session methods in order on one goroutine.
// The owning factory supplies a purpose-bound start that uses the existing
// supervisor. The session takes ownership of inputs and each returned stream,
// including a stream returned alongside an error.
type unslopWorkerSession struct {
	inputs      unslopProducerInputs
	evidence    func(context.Context, askNativeProcess, askProducerReady) (unslopHeldCompilerEvidence, error)
	pinArtifact func(softwareIdentity, func([]byte, softwareIdentity) bool) bool
	start       unslopProducerStart
	expected    askProducerExpected

	before *unslopCapturedInputs

	run           *unslopProducerRun
	ready         unslopProducerReadyObservation
	evidenceFile  updateObject
	built         bool
	inputsChecked bool
	artifactUsed  bool
	artifactHeld  bool
	acknowledged  bool
	closed        bool
	closeErr      error
}

var _ unslopProducerSession = (*unslopWorkerSession)(nil)

func (s *unslopWorkerSession) Before() unslopCapturedInputs {
	if s.inputs == nil || s.closed {
		return unslopCapturedInputs{}
	}
	if s.before == nil {
		before := copyUnslopCapturedInputs(s.inputs.Before())
		s.before = &before
	}
	return copyUnslopCapturedInputs(*s.before)
}

func copyUnslopCapturedInputs(in unslopCapturedInputs) unslopCapturedInputs {
	in.Sources = slices.Clone(in.Sources)
	in.Dependencies = slices.Clone(in.Dependencies)
	in.Configuration = slices.Clone(in.Configuration)
	return in
}

func (s *unslopWorkerSession) Build(ctx context.Context) (unslopBuildInvocation, error) {
	if err := ctx.Err(); err != nil {
		return unslopBuildInvocation{}, err
	}
	if _, bounded := ctx.Deadline(); !bounded || s.closed || s.run != nil ||
		s.inputs == nil || s.evidence == nil || s.pinArtifact == nil || s.start == nil || !s.expected.valid() ||
		s.expected.Source != unslopCaptureSource {
		return unslopBuildInvocation{}, errUnslopProducerSession
	}
	manifest, valid := unslopCapturedManifest(s.Before())
	if !valid || manifest != s.expected.InputManifestSHA {
		return unslopBuildInvocation{}, errUnslopProducerSession
	}
	run := &unslopProducerRun{
		ready: make(chan unslopProducerReadyObservation, 1),
		ack:   make(chan context.Context),
		done:  make(chan struct{}),
	}
	workerCtx, cancel := context.WithCancel(ctx)
	run.cancel = cancel
	s.run = run
	start, expected := s.start, s.expected
	go func() {
		defer close(run.done)
		run.result, run.err = start(workerCtx, expected,
			func(holdCtx context.Context, root askNativeProcess, ready askProducerReady) bool {
				select {
				case run.ready <- unslopProducerReadyObservation{root: root, frame: ready, ctx: holdCtx}:
				case <-holdCtx.Done():
					return false
				}
				select {
				case ackCtx := <-run.ack:
					return holdCtx.Err() == nil && ackCtx.Err() == nil
				case <-holdCtx.Done():
					return false
				}
			})
	}()

	select {
	case s.ready = <-run.ready:
	case <-run.done:
		if err := ctx.Err(); err != nil {
			return unslopBuildInvocation{}, err
		}
		return unslopBuildInvocation{}, errUnslopProducerSession
	case <-ctx.Done():
		return unslopBuildInvocation{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return unslopBuildInvocation{}, err
	}
	if s.ready.ctx.Err() != nil {
		return unslopBuildInvocation{}, errUnslopProducerSession
	}

	ready, root := s.ready.frame, s.ready.root
	if !ready.matches(expected) || root.PID == 0 || root.Creation == 0 {
		return unslopBuildInvocation{}, errUnslopProducerSession
	}
	held, err := s.evidence(s.ready.ctx, root, ready)
	s.evidenceFile = held.stream
	child := held.child
	if err != nil || s.ready.ctx.Err() != nil || held.worker != root || held.stream == nil ||
		child.Capture == nil || child.Capture.NativeProcess == nil ||
		!child.Capture.Complete || child.Capture.Overflow {
		return unslopBuildInvocation{}, errUnslopProducerSession
	}
	compiler := *child.Capture.NativeProcess
	if s.evidenceFile.ID() == ready.ArtifactIdentity || compiler.PID == root.PID || compiler.PID != ready.CompilerProcess.PID ||
		compiler.Creation != ready.CompilerProcess.Created || !child.Started || !child.Assigned ||
		!child.WaitVerified || !child.Reaped || child.TimedOut || child.Exit != 0 {
		return unslopBuildInvocation{}, errUnslopProducerSession
	}
	raw := held.stream.Raw()
	if held.stream.ID() != ready.EvidenceIdentity || len(raw) != ready.EvidenceBytes ||
		digest(raw) != ready.EvidenceSHA || !bytes.Equal(raw, child.Capture.Stdout) {
		return unslopBuildInvocation{}, errUnslopProducerSession
	}
	projection, valid := unslopCargoProjection(raw)
	if !valid {
		return unslopBuildInvocation{}, errUnslopProducerSession
	}
	command, err := json.Marshal(unslopCaptureCommand())
	if err != nil || held.commandSHA != digest(command) || s.ready.ctx.Err() != nil {
		clear(projection)
		return unslopBuildInvocation{}, errUnslopProducerSession
	}
	s.built = true
	process := unslopProcessIdentity{PID: compiler.PID, Created: compiler.Creation}
	return unslopBuildInvocation{
		CommandSHA: held.commandSHA, CargoStreamSHA: ready.EvidenceSHA, CargoJSONSHA: digest(projection),
		CargoStream: bytes.Clone(raw), CargoJSON: projection, NativeProcess: &process, ProducerRoot: root,
		Started: child.Started, Assigned: child.Assigned, WaitVerified: child.WaitVerified,
		Reaped: child.Reaped, TimedOut: child.TimedOut, Exit: child.Exit,
	}, nil
}

func (s *unslopWorkerSession) After(ctx context.Context) (unslopCapturedInputs, error) {
	if err := ctx.Err(); err != nil {
		return unslopCapturedInputs{}, err
	}
	if s.closed || !s.built || s.artifactUsed || s.ready.ctx.Err() != nil {
		return unslopCapturedInputs{}, errUnslopProducerSession
	}
	s.inputsChecked = false
	after, err := s.inputs.After(s.ready.ctx)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return unslopCapturedInputs{}, ctxErr
	}
	if s.ready.ctx.Err() != nil {
		return unslopCapturedInputs{}, errUnslopProducerSession
	}
	if err != nil {
		return unslopCapturedInputs{}, err
	}
	manifest, valid := unslopCapturedManifest(after)
	if !valid || manifest != s.expected.InputManifestSHA || s.ready.ctx.Err() != nil || ctx.Err() != nil {
		return unslopCapturedInputs{}, errUnslopProducerSession
	}
	s.inputsChecked = true
	return after, nil
}

func (s *unslopWorkerSession) WithArtifact(use func([]byte, softwareIdentity) bool) bool {
	if s.closed || !s.inputsChecked || s.artifactUsed || use == nil || s.ready.ctx.Err() != nil {
		return false
	}
	s.artifactUsed = true
	ready := s.ready.frame
	calls := 0
	accepted := false
	pinned := s.pinArtifact(ready.ArtifactIdentity, func(raw []byte, id softwareIdentity) bool {
		calls++
		if calls != 1 || s.ready.ctx.Err() != nil || id != ready.ArtifactIdentity ||
			len(raw) != ready.ArtifactBytes || digest(raw) != ready.ArtifactSHA {
			return false
		}
		s.artifactHeld = true
		defer func() { s.artifactHeld = false }()
		accepted = use(raw, id)
		return accepted
	})
	return pinned && calls == 1 && accepted
}

func (s *unslopWorkerSession) Acknowledge(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.closed || !s.artifactHeld || s.acknowledged || s.ready.ctx.Err() != nil {
		return errUnslopProducerSession
	}
	// The transport owns the one ACK frame. AwaitCompletion verifies that
	// the pipe write, receipt and collection all finished.
	select {
	case s.run.ack <- ctx:
		s.acknowledged = true
		return nil
	case <-s.ready.ctx.Done():
		if err := ctx.Err(); err != nil {
			return err
		}
		return errUnslopProducerSession
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *unslopWorkerSession) AwaitCompletion(ctx context.Context) (unslopProducerCompletion, error) {
	if err := ctx.Err(); err != nil {
		return unslopProducerCompletion{}, err
	}
	if s.closed || !s.artifactHeld || !s.acknowledged {
		return unslopProducerCompletion{}, errUnslopProducerSession
	}
	select {
	case <-s.run.done:
	case <-ctx.Done():
		return unslopProducerCompletion{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return unslopProducerCompletion{}, err
	}
	result := s.run.result
	if s.run.err != nil || result.root != s.ready.root || !result.ACKReceived ||
		!askStrictJobResultComplete(result.Child, s.ready.root) ||
		!result.Child.ResultStdoutComplete || !result.Child.ResultStderrComplete {
		result.ACKReceived = false
		return result.unslopProducerCompletion, errUnslopProducerSession
	}
	return result.unslopProducerCompletion, nil
}

func (s *unslopWorkerSession) workerCollected() bool {
	if s.run == nil {
		return true
	}
	s.run.cancel()
	// Allow the original supervisor to finish its bounded Job and pipe cleanup.
	timer := time.NewTimer(7 * time.Second)
	defer timer.Stop()
	select {
	case <-s.run.done:
		worker := s.run.result
		if !worker.Child.Started {
			return s.ready.root == (askNativeProcess{}) && worker.root == (askNativeProcess{})
		}
		return (s.ready.root == (askNativeProcess{}) || s.ready.root == worker.root) &&
			askStrictJobResultCollected(worker.Child, worker.root)
	case <-timer.C:
		return false
	}
}

func (s *unslopWorkerSession) Close() error {
	if s.closed {
		return s.closeErr
	}
	if s.artifactHeld {
		return errUnslopProducerSession
	}
	s.closed = true
	if !s.workerCollected() {
		// Keep the exact owners when quiescence is unknown. Calling their
		// Close here would release inputs a worker could still be using.
		softwareUnconfirmedCleanup.Lock()
		softwareUnconfirmedCleanup.owners = append(softwareUnconfirmedCleanup.owners, []io.Closer{s})
		softwareUnconfirmedCleanup.Unlock()
		s.closeErr = errSoftwareCleanupUnconfirmed
		return s.closeErr
	}
	if report := closeSoftwareOwnedResources([]io.Closer{s.inputs, s.evidenceFile}); report.Failed != 0 {
		s.closeErr = &softwareCleanupError{report: report}
	}
	return s.closeErr
}

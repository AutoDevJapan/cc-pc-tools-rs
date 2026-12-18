//go:build windows

package main

import (
	"context"
	"errors"
	"testing"
)

type unslopCaptureOutcomeSession struct {
	*unslopSyntheticCapture
	step             func(string) error
	returnPinSuccess bool
}

func (s *unslopCaptureOutcomeSession) WithArtifact(use func([]byte, softwareIdentity) bool) bool {
	accepted := s.unslopSyntheticCapture.WithArtifact(use)
	return accepted || s.returnPinSuccess
}

func (s *unslopCaptureOutcomeSession) Build(ctx context.Context) (unslopBuildInvocation, error) {
	built, err := s.unslopSyntheticCapture.Build(ctx)
	if err != nil {
		return built, err
	}
	return built, s.step("build")
}

func (s *unslopCaptureOutcomeSession) After(ctx context.Context) (unslopCapturedInputs, error) {
	after, err := s.unslopSyntheticCapture.After(ctx)
	if err != nil {
		return after, err
	}
	return after, s.step("after")
}

func (s *unslopCaptureOutcomeSession) Acknowledge(ctx context.Context) error {
	if err := s.unslopSyntheticCapture.Acknowledge(ctx); err != nil {
		return err
	}
	return s.step("ack")
}

func (s *unslopCaptureOutcomeSession) AwaitCompletion(ctx context.Context) (unslopProducerCompletion, error) {
	completed, err := s.unslopSyntheticCapture.AwaitCompletion(ctx)
	if err != nil {
		return completed, err
	}
	return completed, s.step("completion")
}

func (s *unslopCaptureOutcomeSession) Close() error {
	err := s.unslopSyntheticCapture.Close()
	_ = s.step("input-close")
	return err
}

type unslopCaptureOutcomePending struct {
	*syntheticUnslopPending
	step                      func(string) error
	publishBeforeCommitResult bool
}

func (p *unslopCaptureOutcomePending) Seal(r unslopCaptureReceipt) error {
	if err := p.syntheticUnslopPending.Seal(r); err != nil {
		return err
	}
	return p.step("seal")
}

func (p *unslopCaptureOutcomePending) Commit(ctx context.Context) error {
	if p.publishBeforeCommitResult {
		if err := p.syntheticUnslopPending.Commit(ctx); err != nil {
			return err
		}
		return p.step("commit")
	}
	if err := p.step("commit"); err != nil || ctx.Err() != nil {
		p.commits++
		return err
	}
	return p.syntheticUnslopPending.Commit(ctx)
}

func TestUnslopCaptureReportsCancellationAndPublicationAtEachBoundary(t *testing.T) {
	failure := errors.New("synthetic operation failure")
	wrappedCancel := errors.Join(failure, context.Canceled)
	for _, tc := range []struct {
		name, point      string
		cancel           bool
		err              error
		published        bool
		returnPinSuccess bool
		cleanup          string
		reason           string
	}{
		{name: "begin-cancel", point: "begin", cancel: true, reason: "unslop_cancelled"},
		{name: "begin-failure", point: "begin", err: failure, reason: "missing_producer_provenance"},
		{name: "begin-returned-cancel", point: "begin", err: context.Canceled, reason: "unslop_cancelled"},
		{name: "before-cancel", point: "before", cancel: true, reason: "unslop_cancelled"},
		{name: "build-cancel-good-data", point: "build", cancel: true, reason: "unslop_cancelled"},
		{name: "build-returned-cancel", point: "build", err: wrappedCancel, reason: "unslop_cancelled"},
		{name: "build-failure", point: "build", err: failure, reason: "capture_producer_failed_or_uncollected"},
		{name: "after-cancel-good-data", point: "after", cancel: true, reason: "unslop_cancelled"},
		{name: "after-returned-cancel", point: "after", err: context.Canceled, reason: "unslop_cancelled"},
		{name: "after-failure", point: "after", err: failure, reason: "capture_inputs_changed_after_build"},
		{name: "stage-returned-cancel", point: "stage", err: context.Canceled, reason: "unslop_cancelled"},
		{name: "stage-cancel-with-pin-success", point: "stage", err: context.Canceled, returnPinSuccess: true, reason: "unslop_cancelled"},
		{name: "stage-failure", point: "stage", err: failure, reason: "capture_pending_failed_preserved"},
		{name: "ack-returned-cancel", point: "ack", err: context.Canceled, reason: "unslop_cancelled"},
		{name: "ack-failure", point: "ack", err: failure, reason: "capture_ack_failed"},
		{name: "completion-returned-cancel", point: "completion", err: context.Canceled, reason: "unslop_cancelled"},
		{name: "completion-failure", point: "completion", err: failure, reason: "capture_producer_ack_or_exit_unverified"},
		{name: "pin-cancel", point: "pin", cancel: true, reason: "unslop_cancelled"},
		{name: "input-close-cancel", point: "input-close", cancel: true, reason: "unslop_cancelled"},
		{name: "seal-cancel", point: "seal", cancel: true, reason: "unslop_cancelled"},
		{name: "seal-returned-cancel", point: "seal", err: context.Canceled, reason: "unslop_cancelled"},
		{name: "seal-failure", point: "seal", err: failure, reason: "capture_receipt_seal_failed_preserved"},
		{name: "commit-cancel-unpublished", point: "commit", err: context.Canceled, reason: "unslop_cancelled"},
		{name: "commit-ctx-cancel-unpublished", point: "commit", cancel: true, reason: "unslop_cancelled"},
		{name: "commit-deadline-unpublished", point: "commit", err: context.DeadlineExceeded, reason: "unslop_cancelled"},
		{name: "commit-failure-unpublished", point: "commit", err: failure, reason: "capture_receipt_failed_preserved"},
		{name: "commit-cancel-published", point: "commit", cancel: true, published: true, reason: "captured_release_receipt_published"},
		{name: "commit-cancel-error-published", point: "commit", err: context.Canceled, published: true, reason: "capture_receipt_failed_preserved"},
		{name: "abort-failure-after-commit-cancel", point: "commit", err: context.Canceled, cleanup: "abort_failed", reason: "capture_pending_preserved"},
		{name: "export-close-failure-after-commit-cancel", point: "commit", err: context.Canceled, cleanup: "export_close_failed", reason: "capture_export_close_failed"},
		{name: "export-close-failure-after-publication", point: "commit", cancel: true, published: true, cleanup: "export_close_failed", reason: "capture_export_close_failed"},
		{name: "input-close-failure-after-build-cancel", point: "build", cancel: true, cleanup: "input", reason: "capture_cleanup_failed_preserved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var hits int
			step := func(point string) error {
				if point != tc.point {
					return nil
				}
				hits++
				if tc.cancel {
					cancel()
				}
				return tc.err
			}
			session := &unslopCaptureOutcomeSession{
				unslopSyntheticCapture: syntheticUnslopCapture(), step: step, returnPinSuccess: tc.returnPinSuccess,
			}
			if tc.cleanup == "input" {
				session.fault = "close_failed"
			}
			session.cancelBefore = func() { _ = step("before") }
			session.afterPin = func() { _ = step("pin") }
			pending := &unslopCaptureOutcomePending{
				syntheticUnslopPending: &syntheticUnslopPending{fault: tc.cleanup},
				step:                   step, publishBeforeCommitResult: tc.published,
			}
			stages := 0
			access := unslopCaptureAccess{
				begin: func(context.Context) (unslopProducerSession, error) {
					if err := step("begin"); err != nil {
						return nil, err
					}
					return session, nil
				},
				stage: func(context.Context, unslopCaptureReceipt, []byte) (unslopPendingCapture, error) {
					stages++
					return pending, step("stage")
				},
			}
			result := captureUnslopRelease(ctx, access)
			if hits != 1 || (ctx.Err() != nil) != tc.cancel {
				t.Fatal("fault or cancellation boundary was not exercised once")
			}
			wantStage, wantACK, wantWait, wantSeal, wantCommit, wantInputClose := 1, 1, 1, 0, 0, 1
			switch tc.point {
			case "begin", "before", "build", "after":
				wantStage, wantACK, wantWait = 0, 0, 0
			case "stage":
				wantACK, wantWait = 0, 0
			case "ack":
				wantWait = 0
			case "seal":
				wantSeal = 1
			case "commit":
				wantSeal, wantCommit = 1, 1
			}
			if tc.point == "begin" && tc.err != nil {
				wantInputClose = 0
			}
			wantAbort := wantStage
			if tc.published {
				wantAbort = 0
			}
			if stages != wantStage || session.acks != wantACK || session.waits != wantWait ||
				pending.seals != wantSeal || pending.commits != wantCommit || pending.aborts != wantAbort ||
				pending.closes != wantStage || session.closeCalls != wantInputClose {
				t.Fatalf("stage=%d ack=%d wait=%d seal=%d commit=%d abort=%d export-close=%d input-close=%d",
					stages, session.acks, session.waits, pending.seals, pending.commits, pending.aborts, pending.closes, session.closeCalls)
			}
			wantQualified := tc.reason == "captured_release_receipt_published"
			if result.Reason != tc.reason || result.Qualified != wantQualified || (result.Receipt != nil) != wantQualified ||
				result.ReceiptPublished != tc.published || pending.published != tc.published ||
				result.DataAccessGranted || result.UpdatePerformed {
				t.Fatalf("reason=%s, want %s; published=%t; commits=%d abort=%d export-close=%d input-close=%d",
					result.Reason, tc.reason, result.ReceiptPublished, pending.commits, pending.aborts, pending.closes, session.closeCalls)
			}
		})
	}
}

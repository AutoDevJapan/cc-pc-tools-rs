//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

const captureCleanupPrivateDetail = "synthetic-private-path-and-token"

type captureCleanupTestFacts struct {
	BeginCleanupAttempted       int  `json:"begin_cleanup_attempted"`
	BeginCleanupUnconfirmed     int  `json:"begin_cleanup_unconfirmed"`
	BeginCleanupFailed          bool `json:"begin_cleanup_failed"`
	PrelaunchCleanupAttempted   int  `json:"prelaunch_cleanup_attempted"`
	PrelaunchCleanupUnconfirmed int  `json:"prelaunch_cleanup_unconfirmed"`
	PrelaunchCleanupFailed      bool `json:"prelaunch_cleanup_failed"`
	PendingAbortFailed          bool `json:"pending_abort_failed"`
	PendingCloseFailed          bool `json:"pending_close_failed"`
	InputCloseFailed            bool `json:"input_close_failed"`
}

type captureCleanupTestResult struct {
	Reason           string                   `json:"reason"`
	Qualified        bool                     `json:"qualified"`
	Receipt          *unslopCaptureReceipt    `json:"receipt"`
	ReceiptPublished bool                     `json:"receipt_published"`
	Cancelled        bool                     `json:"cancelled"`
	Cleanup          *captureCleanupTestFacts `json:"cleanup"`
}

func captureCleanupJSON(t *testing.T, ctx context.Context, access unslopCaptureAccess) captureCleanupTestResult {
	t.Helper()
	var out bytes.Buffer
	code := runUnslopPurpose(ctx, []string{"--capture-unslop-release"}, &out, unslopPurposeRuntime{capture: access})
	if bytes.Contains(out.Bytes(), []byte(captureCleanupPrivateDetail)) {
		t.Fatal("private cleanup detail reached JSON")
	}
	var result captureCleanupTestResult
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if code != 0 && code != 1 || (code == 0) != result.Qualified {
		t.Fatalf("exit code %d disagrees with qualification %t", code, result.Qualified)
	}
	return result
}

func TestUnslopCaptureReportsPartialAcquisitionCleanup(t *testing.T) {
	for _, tc := range []struct {
		name, reason     string
		canceled, failed bool
		unconfirmed      int
	}{
		{"cancel-and-unconfirmed-close", "unslop_cancelled", true, true, 1},
		{"cancel-and-confirmed-close", "unslop_cancelled", true, false, 0},
		{"acquisition-failure-and-unconfirmed-close", "missing_producer_provenance", false, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var order []int
			first := &historyCleanupTestCloser{id: 1, order: &order}
			second := &historyCleanupTestCloser{id: 2, order: &order, fail: tc.failed}
			primary := errors.New(captureCleanupPrivateDetail)
			if tc.canceled {
				primary = errors.Join(primary, context.Canceled)
			}
			result := captureCleanupJSON(t, context.Background(), unslopCaptureAccess{
				begin: func(context.Context) (unslopProducerSession, error) {
					return nil, finishSoftwareAcquisition(primary, first, second)
				},
				stage: func(context.Context, unslopCaptureReceipt, []byte) (unslopPendingCapture, error) {
					t.Fatal("partial acquisition reached stage")
					return nil, nil
				},
			})
			if !slices.Equal(order, []int{2, 1}) || first.calls != 1 || second.calls != 1 ||
				historyCleanupRegistryContains(second) != tc.failed {
				t.Fatal("partial acquisition did not clean up or retain the same owners")
			}
			want := captureCleanupTestFacts{BeginCleanupAttempted: 2, BeginCleanupUnconfirmed: tc.unconfirmed, BeginCleanupFailed: tc.failed}
			if result.Reason != tc.reason || result.Cancelled != tc.canceled || result.ReceiptPublished ||
				result.Qualified || result.Receipt != nil || result.Cleanup == nil || *result.Cleanup != want {
				t.Fatalf("reason=%q cancelled=%t published=%t cleanup=%+v, want reason=%q cleanup=%+v",
					result.Reason, result.Cancelled, result.ReceiptPublished, result.Cleanup, tc.reason, want)
			}
		})
	}
}

type captureCleanupTestSession struct {
	*unslopSyntheticCapture
	closeFailed bool
	order       *[]string
}

func (s *captureCleanupTestSession) Close() error {
	*s.order = append(*s.order, "input close")
	_ = s.unslopSyntheticCapture.Close()
	if s.closeFailed {
		return errors.New(captureCleanupPrivateDetail)
	}
	return nil
}

type captureCleanupTestPending struct {
	*syntheticUnslopPending
	abortFailed, closeFailed, commitCancelled bool
	order                                     *[]string
}

func (p *captureCleanupTestPending) Commit(ctx context.Context) error {
	if err := p.syntheticUnslopPending.Commit(ctx); err != nil {
		return err
	}
	if p.commitCancelled {
		return errors.Join(context.Canceled, errors.New(captureCleanupPrivateDetail))
	}
	return nil
}

func (p *captureCleanupTestPending) Abort() error {
	*p.order = append(*p.order, "pending abort")
	_ = p.syntheticUnslopPending.Abort()
	if p.abortFailed {
		return errors.New(captureCleanupPrivateDetail)
	}
	return nil
}

func (p *captureCleanupTestPending) Close() error {
	*p.order = append(*p.order, "pending close")
	_ = p.syntheticUnslopPending.Close()
	if p.closeFailed {
		return errors.New(captureCleanupPrivateDetail)
	}
	return nil
}

func TestUnslopCaptureReportsIndependentCleanupFailures(t *testing.T) {
	for _, tc := range []struct {
		name, reason                                              string
		cancelAfterStage, cancelAfterPublication, commitCancelled bool
		abortFailed, pendingCloseFailed, inputCloseFailed         bool
		published, qualified                                      bool
	}{
		{name: "cancel-and-three-failures", reason: "capture_cleanup_failed_preserved", cancelAfterStage: true,
			abortFailed: true, pendingCloseFailed: true, inputCloseFailed: true},
		{name: "cancel-and-abort-fails", reason: "capture_pending_preserved", cancelAfterStage: true, abortFailed: true},
		{name: "cancel-and-cleanup-succeeds", reason: "unslop_cancelled", cancelAfterStage: true},
		{name: "input-close-fails-before-seal", reason: "capture_cleanup_failed_preserved", inputCloseFailed: true},
		{name: "published-and-pending-close-fails", reason: "capture_export_close_failed", cancelAfterPublication: true,
			pendingCloseFailed: true, published: true},
		{name: "published-with-returned-cancellation", reason: "capture_receipt_failed_preserved", commitCancelled: true, published: true},
		{name: "published-with-returned-cancellation-and-close-failure", reason: "capture_export_close_failed",
			commitCancelled: true, pendingCloseFailed: true, published: true},
		{name: "published-and-cleanup-succeeds", reason: "captured_release_receipt_published", published: true, qualified: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var order []string
			session := &captureCleanupTestSession{unslopSyntheticCapture: syntheticUnslopCapture(), closeFailed: tc.inputCloseFailed, order: &order}
			pending := &captureCleanupTestPending{syntheticUnslopPending: &syntheticUnslopPending{},
				abortFailed: tc.abortFailed, closeFailed: tc.pendingCloseFailed, commitCancelled: tc.commitCancelled, order: &order}
			if tc.cancelAfterPublication {
				pending.afterPublication = cancel
			}
			result := captureCleanupJSON(t, ctx, unslopCaptureAccess{
				begin: func(context.Context) (unslopProducerSession, error) { return session, nil },
				stage: func(context.Context, unslopCaptureReceipt, []byte) (unslopPendingCapture, error) {
					if tc.cancelAfterStage {
						cancel()
					}
					return pending, nil
				},
			})
			wantOrder := []string{"input close", "pending close"}
			if tc.cancelAfterStage {
				wantOrder = []string{"pending abort", "pending close", "input close"}
			} else if !tc.published {
				wantOrder = []string{"input close", "pending abort", "pending close"}
			}
			if !slices.Equal(order, wantOrder) || pending.published != tc.published {
				t.Fatalf("cleanup or publication changed: order=%v published=%t", order, pending.published)
			}
			if tc.cancelAfterStage && (session.acks != 0 || session.waits != 0 || pending.commits != 0) {
				t.Fatal("cancelled capture advanced past stage")
			}
			if result.Reason != tc.reason || result.Cancelled != (tc.cancelAfterStage || tc.cancelAfterPublication || tc.commitCancelled) ||
				result.ReceiptPublished != tc.published || result.Qualified != tc.qualified || (result.Receipt != nil) != tc.qualified {
				t.Errorf("unexpected outcome: reason=%q cancelled=%t published=%t qualified=%t",
					result.Reason, result.Cancelled, result.ReceiptPublished, result.Qualified)
			}
			want := captureCleanupTestFacts{PendingAbortFailed: tc.abortFailed, PendingCloseFailed: tc.pendingCloseFailed, InputCloseFailed: tc.inputCloseFailed}
			if want == (captureCleanupTestFacts{}) {
				if result.Cleanup != nil {
					t.Fatalf("unexpected cleanup failure: %+v", result.Cleanup)
				}
			} else if result.Cleanup == nil || *result.Cleanup != want {
				t.Fatalf("cleanup=%+v, want %+v", result.Cleanup, want)
			}
		})
	}
}

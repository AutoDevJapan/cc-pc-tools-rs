//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
)

type unslopTestProvider struct {
	release unslopReleaseOrigin
	packet  unslopPacketOrigin
	err     error
}

type unslopSyntheticCapture struct {
	before, after                       unslopCapturedInputs
	build                               unslopBuildInvocation
	completion                          unslopProducerCompletion
	raw                                 []byte
	id                                  softwareIdentity
	fault                               string
	builds, artifactReads, acks, waits  int
	closed, artifactHeld                bool
	closeCalls                          int
	cancelBefore                        func()
	afterAck, afterCompletion, afterPin func()
}

type syntheticUnslopPending struct {
	seals, commits, aborts, closes int
	fault                          string
	published                      bool
	afterSeal, afterPublication    func()
}

func (p *syntheticUnslopPending) Seal(receipt unslopCaptureReceipt) error {
	p.seals++
	if p.fault == "seal_failed" || !receipt.ProducerAcknowledged || !receipt.ProducerReaped {
		return errors.New("synthetic receipt could not be sealed")
	}
	if p.afterSeal != nil {
		p.afterSeal()
	}
	return nil
}

func (p *syntheticUnslopPending) Commit(context.Context) error {
	p.commits++
	if p.fault == "commit_failed" || p.seals != 1 {
		return errors.New("synthetic commit failed")
	}
	p.published = p.fault != "commit_without_publication"
	if p.published && p.afterPublication != nil {
		p.afterPublication()
	}
	if p.fault == "published_commit_error" {
		return errors.New("synthetic error after publication")
	}
	return nil
}

func (p *syntheticUnslopPending) Abort() error {
	p.aborts++
	if p.fault == "abort_failed" {
		return errors.New("synthetic abort failed")
	}
	return nil
}

func (p *syntheticUnslopPending) Published() bool { return p.published }

func (p *syntheticUnslopPending) Close() error {
	p.closes++
	if p.fault == "export_close_failed" {
		return errors.New("synthetic export close failed")
	}
	return nil
}

func (s *unslopSyntheticCapture) Before() unslopCapturedInputs {
	if s.cancelBefore != nil {
		s.cancelBefore()
	}
	return s.before
}
func (s *unslopSyntheticCapture) Build(context.Context) (unslopBuildInvocation, error) {
	s.builds++
	return s.build, nil
}
func (s *unslopSyntheticCapture) After(context.Context) (unslopCapturedInputs, error) {
	return s.after, nil
}
func (s *unslopSyntheticCapture) WithArtifact(use func([]byte, softwareIdentity) bool) bool {
	s.artifactReads++
	if s.fault == "pin_skipped_callback" {
		return true
	}
	s.artifactHeld = true
	defer func() { s.artifactHeld = false }()
	accepted := use(s.raw, s.id)
	if s.fault == "pin_repeated_callback" {
		return use(s.raw, s.id)
	}
	pinned := accepted && s.fault != "pin_final_failed"
	if pinned && s.afterPin != nil {
		s.afterPin()
	}
	return pinned
}
func (s *unslopSyntheticCapture) Acknowledge(context.Context) error {
	s.acks++
	if !s.artifactHeld || s.fault == "ack_failed" {
		return errors.New("synthetic ack failed")
	}
	if s.afterAck != nil {
		s.afterAck()
	}
	return nil
}

func (s *unslopSyntheticCapture) AwaitCompletion(context.Context) (unslopProducerCompletion, error) {
	s.waits++
	if !s.artifactHeld || s.acks != 1 {
		return unslopProducerCompletion{}, errors.New("worker completion requested without a held artifact and ACK")
	}
	if s.afterCompletion != nil {
		s.afterCompletion()
	}
	return s.completion, nil
}

func (s *unslopSyntheticCapture) Close() error {
	s.closeCalls++
	s.closed = true
	if s.fault == "close_failed" {
		return errors.New("synthetic cleanup failed")
	}
	return nil
}

func syntheticUnslopCapture() *unslopSyntheticCapture {
	input := func(path string, blob bool) unslopCapturedInput {
		b := ""
		if blob {
			b = unslopCaptureSourceBlobs()[path]
		}
		return unslopCapturedInput{Path: path, Blob: b, SHA: digest([]byte(path)), Identity: softwareIdentity{"synthetic-volume", path, "synthetic-created"}}
	}
	var sources []unslopCapturedInput
	for path := range unslopCaptureSourceBlobs() {
		sources = append(sources, input(path, true))
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].Path < sources[j].Path })
	before := unslopCapturedInputs{Source: unslopCaptureSource, Merge: unslopCaptureSource, Tree: unslopCaptureTree, Namespace: unslopCaptureRoot, NamespaceIdentity: softwareIdentity{"v", "synthetic-new-directory", "created"}, ConfigurationSHA: digest([]byte("synthetic-config")), ToolchainSHA: digest([]byte("synthetic-toolchain")), LockSHA: digest([]byte("synthetic-lock")), Sources: sources, Dependencies: []unslopCapturedInput{input("vendor/example-1.0.0/src/lib.rs", false)}, Configuration: []unslopCapturedInput{input("cargo-home/config.toml", false)}}
	encoded, _ := json.Marshal(before)
	var after unslopCapturedInputs
	_ = json.Unmarshal(encoded, &after)
	cmd, _ := json.Marshal(unslopCaptureCommand())
	output := map[string]any{"reason": "compiler-artifact", "target": map[string]any{"name": "godd-unslop", "kind": []string{"bin"}}, "executable": unslopCaptureOutput, "fresh": false}
	b, _ := json.Marshal(output)
	b = append(b, []byte("\n{\"reason\":\"build-finished\",\"success\":true}\n")...)
	// The producer worker and its compiler are separate held processes.
	worker := askNativeProcess{PID: 2, Creation: 3}
	return &unslopSyntheticCapture{
		before: before,
		after:  after,
		raw:    []byte("synthetic new exe"),
		id:     softwareIdentity{"v", "new exe", "created"},
		build: unslopBuildInvocation{
			NativeProcess: &unslopProcessIdentity{PID: 1, Created: 1}, ProducerRoot: worker,
			CommandSHA: digest(cmd), CargoJSONSHA: digest(b), CargoStreamSHA: digest(b),
			CargoStream: append([]byte(nil), b...), CargoJSON: b,
			Started: true, Assigned: true, WaitVerified: true, Reaped: true,
		},
		completion: unslopProducerCompletion{
			ACKReceived: true,
			Child: askChildResult{
				Started: true, Assigned: true, WaitVerified: true, Reaped: true,
				ResultStdoutComplete: true, ResultStderrComplete: true,
				CollectionObserved: 2, CollectionTotal: 2, CollectionSignalled: 2, CollectionTotalKnown: true,
				CollectionRootPID: worker.PID, CollectionRootCreation: worker.Creation,
			},
		},
	}
}

func TestUnslopCaptureRequiresBeforeAfterCargoAndController(t *testing.T) {
	for _, fault := range []string{"normal", "missing_provider", "source_missing_before", "config_missing_before", "dependency_missing_before", "embedded_guide_missing", "input_added_after", "input_identity_changed", "wrong_command", "missing_call_id", "missing_producer_root", "failed_child", "uncollected_child", "missing_cargo_json", "cargo_hash_mismatch", "stream_missing", "stream_digest_invalid", "stream_changed", "cargo_failed", "cargo_fresh", "cargo_wrong_output", "cargo_duplicate_output", "cancelled", "cancelled_in_before", "ack_failed", "pin_final_failed", "pin_skipped_callback", "pin_repeated_callback", "publish_failed", "seal_failed", "cancel_after_seal", "commit_failed", "commit_without_publication", "published_commit_error", "export_close_failed", "close_failed"} {
		t.Run(fault, func(t *testing.T) {
			s := syntheticUnslopCapture()
			s.fault = fault
			switch fault {
			case "source_missing_before":
				s.before.Sources = nil
			case "config_missing_before":
				s.before.Configuration = nil
			case "dependency_missing_before":
				s.before.Dependencies = nil
			case "embedded_guide_missing":
				s.before.Sources = s.before.Sources[:4]
			case "input_added_after":
				s.after.Sources = append(s.after.Sources, s.after.Sources[0])
			case "input_identity_changed":
				s.after.Sources[0].Identity.FileID = "changed"
			case "wrong_command":
				s.build.CommandSHA = strings.Repeat("0", 64)
			case "missing_call_id":
				s.build.NativeProcess = nil
			case "missing_producer_root":
				s.build.ProducerRoot = askNativeProcess{}
			case "failed_child":
				s.build.Exit = 1
			case "uncollected_child":
				s.build.Reaped = false
			case "missing_cargo_json":
				s.build.CargoJSON = nil
			case "cargo_hash_mismatch":
				s.build.CargoJSONSHA = strings.Repeat("0", 64)
			case "stream_missing":
				s.build.CargoStream = nil
				s.build.CargoStreamSHA = ""
			case "stream_digest_invalid":
				s.build.CargoStreamSHA = "invalid-not-a-digest"
			case "stream_changed":
				s.build.CargoStream = []byte("changed source stream")
			case "cargo_failed":
				s.build.CargoJSON = []byte(`{"reason":"build-finished","success":false}`)
			case "cargo_fresh":
				s.build.CargoJSON = []byte(strings.ReplaceAll(string(s.build.CargoJSON), `"fresh":false`, `"fresh":true`))
			case "cargo_wrong_output":
				s.build.CargoJSON = []byte(strings.ReplaceAll(string(s.build.CargoJSON), unslopCaptureOutput, unslopCaptureOutput+".other"))
			case "cargo_duplicate_output":
				s.build.CargoJSON = append(s.build.CargoJSON, s.build.CargoJSON...)
			}
			if fault == "cargo_failed" || fault == "cargo_fresh" || fault == "cargo_wrong_output" || fault == "cargo_duplicate_output" {
				s.build.CargoJSONSHA = digest(s.build.CargoJSON)
				s.build.CargoStream = append([]byte(nil), s.build.CargoJSON...)
				s.build.CargoStreamSHA = digest(s.build.CargoStream)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if fault == "cancelled" {
				cancel()
			}
			if fault == "cancelled_in_before" {
				s.cancelBefore = cancel
			}
			pubs := 0
			pending := &syntheticUnslopPending{fault: fault, afterSeal: func() {
				if !s.closed || s.waits != 1 {
					t.Fatal("receipt sealed before worker collection and input cleanup")
				}
				if fault == "cancel_after_seal" {
					cancel()
				}
			}}
			a := unslopCaptureAccess{begin: func(context.Context) (unslopProducerSession, error) { return s, nil }, stage: func(_ context.Context, r unslopCaptureReceipt, b []byte) (unslopPendingCapture, error) {
				pubs++
				if len(b) != len(s.raw) || &b[0] != &s.raw[0] || r.CandidateSHA != digest(s.raw) || r.InstalledTarget != unslopInstalledPath || r.CandidateIdentity != s.id || !r.CompleteCompiledInputs || r.ProducerReaped || r.ProducerAcknowledged || s.acks != 0 || s.waits != 0 {
					t.Fatal("publisher received unbound artifact")
				}
				if fault == "publish_failed" {
					return pending, errors.New("synthetic publication failure")
				}
				return pending, nil
			}}
			if fault == "missing_provider" {
				a.begin = nil
			}
			r := captureUnslopRelease(ctx, a)
			if fault == "normal" {
				if !r.Qualified || r.Receipt == nil || !r.Receipt.ProducerAcknowledged || !r.Receipt.ProducerReaped ||
					pubs != 1 || pending.seals != 1 || pending.commits != 1 ||
					s.builds != 1 || s.artifactReads != 1 || s.acks != 1 || s.waits != 1 || !s.closed {
					t.Fatal("complete capture did not publish once", r)
				}
			} else if r.Qualified || r.Receipt != nil {
				t.Fatal("unproven capture accepted", r)
			}
			wantPublished := fault == "normal" || fault == "published_commit_error" || fault == "export_close_failed"
			if r.ReceiptPublished != wantPublished || pending.published != wantPublished {
				t.Fatal("capture did not preserve actual publication status", r)
			}
			wantCommit := wantPublished || fault == "commit_failed" || fault == "commit_without_publication"
			if (pending.commits == 1) != wantCommit || pending.commits > 1 {
				t.Fatal("capture made an unexpected commit attempt", fault, pending.commits)
			}
			if fault == "export_close_failed" && r.Reason != "capture_export_close_failed" {
				t.Fatal("published export close failure was not distinguished", r)
			}
			wantAbort := 0
			if pubs > 0 && !wantPublished {
				wantAbort = 1
			}
			if pending.closes != pubs || pending.aborts != wantAbort {
				t.Fatal("capture did not clean up the same pending export", fault, pending.closes, pending.aborts)
			}
			if (fault == "publish_failed" || fault == "ack_failed") && s.waits != 0 {
				t.Fatal("failed staging or ACK reached worker completion")
			}
			if fault == "missing_producer_root" && (pubs != 0 || s.acks != 0 || s.waits != 0) {
				t.Fatal("capture without a held worker root reached acknowledgement")
			}
			if fault == "source_missing_before" || fault == "config_missing_before" || fault == "dependency_missing_before" || fault == "embedded_guide_missing" || fault == "cancelled" || fault == "cancelled_in_before" || fault == "missing_provider" {
				if s.builds != 0 || s.artifactReads != 0 || pubs != 0 {
					t.Fatal("invalid before-capture reached build")
				}
			}
			if r.DataAccessGranted || r.UpdatePerformed {
				t.Fatal("capture claimed installation")
			}
		})
	}
}

func TestUnslopCaptureStagesBeforeAcknowledging(t *testing.T) {
	session := syntheticUnslopCapture()
	pending := &syntheticUnslopPending{}
	access := unslopCaptureAccess{
		begin: func(context.Context) (unslopProducerSession, error) { return session, nil },
		stage: func(_ context.Context, receipt unslopCaptureReceipt, _ []byte) (unslopPendingCapture, error) {
			if session.acks != 0 || receipt.ProducerAcknowledged || receipt.ProducerReaped {
				t.Fatal("pending export must be held before ACK and worker collection")
			}
			return pending, nil
		},
	}
	result := captureUnslopRelease(context.Background(), access)
	if !result.Qualified || pending.commits != 1 {
		t.Fatal("capture did not publish after successful completion", result)
	}
}

func TestUnslopCaptureRequiresBoundProducerCompletion(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fault func(*unslopProducerCompletion)
	}{
		{"ack-not-received", func(c *unslopProducerCompletion) { c.ACKReceived = false }},
		{"unreaped", func(c *unslopProducerCompletion) { c.Child.Reaped = false }},
		{"unknown-total", func(c *unslopProducerCompletion) { c.Child.CollectionTotalKnown = false }},
		{"unsignalled-member", func(c *unslopProducerCompletion) { c.Child.CollectionSignalled-- }},
		{"different-root", func(c *unslopProducerCompletion) { c.Child.CollectionRootPID++ }},
		{"different-generation", func(c *unslopProducerCompletion) { c.Child.CollectionRootCreation++ }},
		{"incomplete-stdout", func(c *unslopProducerCompletion) { c.Child.ResultStdoutComplete = false }},
		{"incomplete-stderr", func(c *unslopProducerCompletion) { c.Child.ResultStderrComplete = false }},
		{"failed-worker", func(c *unslopProducerCompletion) { c.Child.Exit = 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := syntheticUnslopCapture()
			tc.fault(&session.completion)
			pending := &syntheticUnslopPending{}
			access := unslopCaptureAccess{
				begin: func(context.Context) (unslopProducerSession, error) { return session, nil },
				stage: func(context.Context, unslopCaptureReceipt, []byte) (unslopPendingCapture, error) {
					return pending, nil
				},
			}
			result := captureUnslopRelease(context.Background(), access)
			if result.Qualified || result.ReceiptPublished || result.Receipt != nil ||
				result.Reason != "capture_producer_ack_or_exit_unverified" {
				t.Fatal("unverified worker was accepted", result)
			}
			if session.acks != 1 || session.waits != 1 || !session.closed ||
				pending.seals != 0 || pending.commits != 0 || pending.aborts != 1 || pending.closes != 1 {
				t.Fatal("unverified worker did not return through its pending cleanup path")
			}
		})
	}
}

func TestUnslopCaptureDistinguishesArtifactCancellation(t *testing.T) {
	for _, tc := range []struct {
		name, cancelAt, fault, reason string
		acks, waits                   int
	}{
		{name: "after-stage", cancelAt: "stage", reason: "unslop_cancelled"},
		{name: "stage-error-with-cancel", cancelAt: "stage", fault: "stage", reason: "unslop_cancelled"},
		{name: "during-ack", cancelAt: "ack", reason: "unslop_cancelled", acks: 1},
		{name: "during-completion", cancelAt: "completion", reason: "unslop_cancelled", acks: 1, waits: 1},
		{name: "after-pin", cancelAt: "pin", reason: "unslop_cancelled", acks: 1, waits: 1},
		{name: "stage-failure", fault: "stage", reason: "capture_pending_failed_preserved"},
		{name: "ack-failure", fault: "ack", reason: "capture_ack_failed", acks: 1},
		{name: "completion-failure", fault: "completion", reason: "capture_producer_ack_or_exit_unverified", acks: 1, waits: 1},
		{name: "pin-failure", fault: "pin", reason: "capture_artifact_unqualified", acks: 1, waits: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			session := syntheticUnslopCapture()
			pending := &syntheticUnslopPending{}
			switch tc.cancelAt {
			case "ack":
				session.afterAck = cancel
			case "completion":
				session.afterCompletion = cancel
			case "pin":
				session.afterPin = cancel
			}
			switch tc.fault {
			case "ack":
				session.fault = "ack_failed"
			case "completion":
				session.completion.ACKReceived = false
			case "pin":
				session.fault = "pin_final_failed"
			}
			stages := 0
			access := unslopCaptureAccess{
				begin: func(context.Context) (unslopProducerSession, error) { return session, nil },
				stage: func(context.Context, unslopCaptureReceipt, []byte) (unslopPendingCapture, error) {
					stages++
					if !session.artifactHeld {
						t.Fatal("pending export was staged outside the artifact hold")
					}
					if tc.cancelAt == "stage" {
						cancel()
					}
					if tc.fault == "stage" {
						return pending, errors.New("synthetic stage failure")
					}
					return pending, nil
				},
			}
			result := captureUnslopRelease(ctx, access)
			if (ctx.Err() != nil) != (tc.cancelAt != "") {
				t.Fatalf("test did not reach %q cancellation boundary", tc.cancelAt)
			}
			if result.Qualified || result.ReceiptPublished || result.Receipt != nil ||
				result.DataAccessGranted || result.UpdatePerformed || pending.published {
				t.Fatalf("unfinished capture claimed publication: %+v", result)
			}
			if stages != 1 || session.acks != tc.acks || session.waits != tc.waits || session.closeCalls != 1 ||
				pending.seals != 0 || pending.commits != 0 || pending.aborts != 1 || pending.closes != 1 {
				t.Fatalf("stage=%d ack=%d wait=%d input-close=%d seal=%d commit=%d abort=%d export-close=%d",
					stages, session.acks, session.waits, session.closeCalls, pending.seals, pending.commits, pending.aborts, pending.closes)
			}
			if result.Reason != tc.reason {
				t.Fatalf("reason=%s, want %s; unpublished; original pending Abort/Close=1/1; input Close=1", result.Reason, tc.reason)
			}
		})
	}
}

func TestUnslopCaptureCancellationPreservesCleanupAndPublication(t *testing.T) {
	for _, tc := range []struct {
		name, pendingFault, sessionFault, reason string
		cancelOnPublication, qualified           bool
	}{
		{name: "abort-fails", pendingFault: "abort_failed", reason: "capture_pending_preserved"},
		{name: "pending-close-fails", pendingFault: "export_close_failed", reason: "capture_export_close_failed"},
		{name: "input-close-fails", sessionFault: "close_failed", reason: "capture_cleanup_failed_preserved"},
		{name: "published", cancelOnPublication: true, qualified: true, reason: "captured_release_receipt_published"},
		{name: "published-commit-error", cancelOnPublication: true, pendingFault: "published_commit_error", reason: "capture_receipt_failed_preserved"},
		{name: "published-close-fails", cancelOnPublication: true, pendingFault: "export_close_failed", reason: "capture_export_close_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			session := syntheticUnslopCapture()
			session.fault = tc.sessionFault
			pending := &syntheticUnslopPending{fault: tc.pendingFault}
			if tc.cancelOnPublication {
				pending.afterPublication = cancel
			}
			access := unslopCaptureAccess{
				begin: func(context.Context) (unslopProducerSession, error) { return session, nil },
				stage: func(context.Context, unslopCaptureReceipt, []byte) (unslopPendingCapture, error) {
					if !tc.cancelOnPublication {
						cancel()
					}
					return pending, nil
				},
			}
			result := captureUnslopRelease(ctx, access)
			if ctx.Err() != context.Canceled || result.Reason != tc.reason ||
				result.Qualified != tc.qualified || (result.Receipt != nil) != tc.qualified ||
				result.ReceiptPublished != tc.cancelOnPublication || pending.published != tc.cancelOnPublication {
				t.Fatalf("lost cancellation, cleanup, or publication outcome: %+v", result)
			}
			wantCommit, wantAbort := 0, 1
			if tc.cancelOnPublication {
				wantCommit, wantAbort = 1, 0
			}
			if pending.seals != wantCommit || pending.commits != wantCommit || pending.aborts != wantAbort ||
				pending.closes != 1 || session.closeCalls != 1 {
				t.Fatalf("wrong cleanup or publication count: seal=%d commit=%d abort=%d export-close=%d input-close=%d",
					pending.seals, pending.commits, pending.aborts, pending.closes, session.closeCalls)
			}
		})
	}
}

func TestUnslopLegacyCannotAdoptHistoricalDigestAsProducerProof(t *testing.T) {
	reads := 0
	r := executeUnslopUpdate(context.Background(), true, unslopUpdateAccess{origin: unslopTestProvider{}, open: func(string) (updateObject, error) { reads++; return nil, nil }})
	if r.Qualified || r.Prepared || reads != 0 || r.Reason != "missing_compiled_input_provenance" {
		t.Fatal(r)
	}
}

func (p unslopTestProvider) Release(context.Context) (unslopReleaseOrigin, error) {
	return p.release, p.err
}
func (p unslopTestProvider) Packet(context.Context) (unslopPacketOrigin, error) {
	return p.packet, p.err
}

func TestUnslopReleaseConsumerUsesOriginBeforeHeldSoftware(t *testing.T) {
	for _, fault := range []string{"verify", "prepare", "missing_provider", "provider_error", "bad_producer", "failed_build", "failed_acceptance", "incomplete_inputs", "source_unverified", "same_hash_wrong_identity", "bad_candidate", "bad_old", "collision", "partial", "pin_failed_after_callback", "pin_skipped_callback", "pin_repeated_callback", "cancelled"} {
		t.Run(fault, func(t *testing.T) {
			plan := unslopReleasePlan{source: unslopSourceHead, merge: unslopMergedHead, candidateSHA: unslopCandidateSHA, installedSHA: unslopInstalledSHA, producerRecord: "synthetic-producer-record", producerResult: "synthetic-producer-result", buildEvidenceSHA: digest([]byte("synthetic-build-evidence")), acceptanceSHA: digest([]byte("synthetic-acceptance"))}
			candidate := []byte("owned synthetic new software")
			before := []byte("owned synthetic old software")
			plan.candidateSHA, plan.installedSHA = digest(candidate), digest(before)
			oldID, newID := softwareIdentity{"v", "old", "c"}, softwareIdentity{"v", "new", "c"}
			proof := unslopReleaseOrigin{ID: unslopOriginID, Source: plan.source, Merge: plan.merge, CandidateSHA: plan.candidateSHA, InstalledSHA: plan.installedSHA, ProducerRecord: plan.producerRecord, ProducerResult: plan.producerResult, BuildEvidenceSHA: plan.buildEvidenceSHA, AcceptanceSHA: plan.acceptanceSHA, CandidateIdentity: newID, InstalledIdentity: oldID, SourceIdentity: "verified-original-source", ProducerExit: 0, CLIExit: 0, MCPExit: 0}
			proof.CompleteCompiledInputs = fault != "incomplete_inputs"
			if fault == "bad_producer" {
				proof.ProducerResult = "caller-asserted"
			}
			if fault == "failed_build" {
				proof.ProducerExit = 1
			}
			if fault == "failed_acceptance" {
				proof.CLIExit = 2
			}
			if fault == "source_unverified" {
				proof.SourceIdentity = ""
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if fault == "cancelled" {
				cancel()
			}
			opens, writes, candidateReads := 0, 0, 0
			var written [][]byte
			old := &fakeUpdateObject{raw: before, id: oldID, acl: "synthetic-acl"}
			if fault == "bad_old" {
				old.raw = []byte("different old")
			}
			old.write = func(path string, raw []byte, acl string) (softwareIdentity, error) {
				if path != unslopStagePath && path != unslopBackupPath || acl != old.acl {
					t.Fatal("other write or ACL")
				}
				expected := before
				if path == unslopStagePath {
					expected = candidate
				}
				if len(raw) != len(expected) || &raw[0] != &expected[0] {
					t.Fatal("verified bytes reopened or copied")
				}
				writes++
				written = append(written, append([]byte(nil), raw...))
				id := softwareIdentity{"v", path, "c"}
				if fault == "partial" && path == unslopStagePath {
					return id, errors.New("synthetic failure")
				}
				return id, nil
			}
			access := unslopUpdateAccess{origin: unslopTestProvider{release: proof}, source: func(context.Context, unslopReleaseOrigin) bool { return fault != "source_unverified" }, open: func(path string) (updateObject, error) {
				opens++
				if path != unslopInstalledPath {
					t.Fatal("other target")
				}
				return old, nil
			}, absent: func(string) bool { return fault != "collision" }, candidate: func(expected softwareIdentity, use func([]byte, softwareIdentity) bool) bool {
				candidateReads++
				if fault == "pin_skipped_callback" {
					return true
				}
				id := newID
				if fault == "same_hash_wrong_identity" {
					id.FileID = "replaced"
				}
				raw := candidate
				if fault == "bad_candidate" {
					raw = []byte("wrong software")
				}
				accepted := use(raw, id)
				if fault == "pin_repeated_callback" {
					return use(raw, id)
				}
				return accepted && fault != "pin_failed_after_callback"
			}}
			if fault == "missing_provider" {
				access.origin = nil
			}
			if fault == "provider_error" {
				access.origin = unslopTestProvider{err: errUnslopOrigin}
			}
			prepare := fault != "verify" && fault != "pin_failed_after_callback" && fault != "pin_skipped_callback" && fault != "pin_repeated_callback"
			result := executeUnslopReleasePlan(ctx, prepare, plan, access)
			switch fault {
			case "verify":
				if !result.Qualified || result.Prepared || writes != 0 {
					t.Fatal(result)
				}
			case "prepare":
				if !result.Qualified || !result.Prepared || writes != 2 || len(written) != 2 {
					t.Fatal(result)
				}
			case "partial":
				if result.Qualified || result.Prepared || len(result.Created) != 2 || result.Reason != "prepare_incomplete_preserved" {
					t.Fatal(result)
				}
			default:
				if result.Qualified || result.Prepared || writes != 0 {
					t.Fatal("invalid reached prepare", result)
				}
			}
			if fault == "missing_provider" || fault == "provider_error" || fault == "bad_producer" || fault == "failed_build" || fault == "failed_acceptance" || fault == "incomplete_inputs" || fault == "source_unverified" || fault == "cancelled" {
				if opens != 0 || candidateReads != 0 {
					t.Fatal("unqualified origin reached software")
				}
			}
			if opens > 0 && !old.closed {
				t.Fatal("old handle not closed")
			}
			if result.Qualified && !result.CompleteCompiledInputs || result.SoftwareReplaceAllowed || result.DataAccessGranted || result.UpdatePerformed {
				t.Fatal("preparation invented provenance or installation")
			}
		})
	}
}

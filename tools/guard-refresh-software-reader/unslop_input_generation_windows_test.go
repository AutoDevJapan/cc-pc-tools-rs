//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"
)

const (
	legacyCaptureFixtureSource  = "0c12029d1a383f406bd0bdbf87d40bc2af1b1279"
	legacyCaptureFixtureTree    = "b1888c01a2710fd4a47c88f171e08139da908fde"
	currentCaptureFixtureSource = "1bd3b151dad2da57a065658b69702da95336a880"
	currentCaptureFixtureTree   = "f4cb18dd3ed6a506c03a428aab973bfbd3dd60ab"
)

func currentCaptureInputFixture(legacy unslopCapturedInputs) unslopCapturedInputs {
	// Source blob pins from the fixed GoDD-Unslop tree used by #729.
	// Identities and SHA-256 values here are synthetic test data.
	pins := [...]struct{ path, blob string }{
		{".gitattributes", "3403225fd205479425d02934cc0ae8e1b8d873cb"},
		{"Cargo.lock", "5c2827a6444df81484bc67b3fccbfef8340b478f"},
		{"Cargo.toml", "cc12d831c42c4f8d96d9d5d213f21d2e78409dd6"},
		{"docs/distribution/godd-unslop-SKILL.md", "4bd529443afd797b3ab06038c44bbface7b418eb"},
		{"src/claude_display.rs", "6657f8c7f7b939f31e39d0491545dc31707f4e75"},
		{"src/claude_display/windows_cache.rs", "d5e56d0421b896d00bcded0bfd212db75d96b752"},
		{"src/format.rs", "33d4e62843d2f277888960e22e2164aa5daa6aff"},
		{"src/lib.rs", "c0b8add51724aafd79c8be5d796baf654da7edb6"},
		{"src/main.rs", "a065df2ff4beae22b11b29c51c0efd78f3bb3535"},
		{"src/relationships.rs", "4e546a6d4239259c97b27ee35e2d1a6be5cf5e51"},
		{"src/repository_skill.rs", "35349aabb26956a069ac9c098a28c5028cd1926c"},
		{"src/repository_skill/unix_metadata.rs", "93b54676cb5033ebba0175a2da80eb848088674c"},
		{"src/rewrite.rs", "9c353f916af3bf026c3e614178ccb59549853f57"},
		{"src/rpc.rs", "96588391c0dbdea04826836e00eff98cddacf94d"},
		{"src/skill.rs", "d1aafcaba874bbd73ca365ad1a222507414e5209"},
		{"src/style.rs", "3f571c81feb21ad1ed07a26151bbfa881a8e6e73"},
	}
	current := copyUnslopCapturedInputs(legacy)
	current.Source, current.Merge, current.Tree = currentCaptureFixtureSource, currentCaptureFixtureSource, currentCaptureFixtureTree
	current.Namespace = unslopSourceRoot + "/target/unslop-captured-release-1bd3b151dad2"
	current.Sources = make([]unslopCapturedInput, 0, len(pins))
	for _, pin := range pins {
		observed := unslopCapturedInput{
			Path: pin.path, Blob: pin.blob, SHA: digest([]byte("fixture " + pin.path + " " + pin.blob)),
			Identity: softwareIdentity{Volume: "fixture-source-volume", FileID: pin.path, Created: "fixture"},
		}
		current.Sources = append(current.Sources, observed)
		if observed.Path == "Cargo.lock" {
			current.LockSHA = observed.SHA
		}
	}
	return current
}

type captureGenerationTestLease struct {
	*unslopFactoryTestLease
}

func (l *captureGenerationTestLease) Execution(context.Context, unslopToolchainPurpose) (unslopHeldExecution, error) {
	l.observations++
	// A valid source manifest may reach toolchain inspection, but this test
	// supplies no qualified toolchain and must never start a worker.
	return unslopHeldExecution{}, errUnslopFactoryToolchain
}

func (l *captureGenerationTestLease) Start(context.Context, unslopWorkerLaunch,
	func(context.Context, unslopWorkerLaunch, askNativeProcess, askProducerReady) bool,
) (askProducerWorkerResult, error) {
	l.starts++
	return askProducerWorkerResult{}, errUnslopFactoryLaunch
}

func TestUnslopFactoryDistinguishesFixedSourceGenerations(t *testing.T) {
	legacy := syntheticUnslopCapture().before
	current := currentCaptureInputFixture(legacy)
	if legacy.Source != legacyCaptureFixtureSource || legacy.Merge != legacyCaptureFixtureSource ||
		legacy.Tree != legacyCaptureFixtureTree || len(legacy.Sources) != 10 ||
		current.Namespace == legacy.Namespace || len(current.Sources) != 16 {
		t.Fatal("fixed legacy or current input generation changed")
	}

	currentByPath := make(map[string]unslopCapturedInput, len(current.Sources))
	for _, input := range current.Sources {
		currentByPath[input.Path] = input
	}
	samePaths, changedLock := copyUnslopCapturedInputs(legacy), copyUnslopCapturedInputs(legacy)
	samePaths.LockSHA, changedLock.LockSHA = current.LockSHA, current.LockSHA
	unrelatedLockSHA := copyUnslopCapturedInputs(legacy)
	unrelatedLockSHA.LockSHA = current.LockSHA
	changedHeldLockSHA := copyUnslopCapturedInputs(legacy)
	for i, input := range legacy.Sources {
		replacement, ok := currentByPath[input.Path]
		if !ok || replacement.Blob == input.Blob {
			t.Fatalf("generations must use different blobs for %s", input.Path)
		}
		samePaths.Sources[i] = replacement
		if input.Path == "Cargo.lock" {
			changedLock.Sources[i] = replacement
			changedHeldLockSHA.Sources[i].SHA = replacement.SHA
		}
	}

	currentBlobsWithLegacyMetadata := copyUnslopCapturedInputs(legacy)
	currentBlobsWithLegacyMetadata.Sources = current.Sources
	currentBlobsWithLegacyMetadata.LockSHA = current.LockSHA
	legacyBlobsWithCurrentMetadata := copyUnslopCapturedInputs(current)
	legacyBlobsWithCurrentMetadata.Sources = legacy.Sources
	legacyBlobsWithCurrentMetadata.LockSHA = legacy.LockSHA
	legacyInCurrentNamespace := copyUnslopCapturedInputs(legacy)
	legacyInCurrentNamespace.Namespace = current.Namespace

	for _, tc := range []struct {
		name         string
		inputs       unslopCapturedInputs
		manifestOK   bool
		reason       string
		observations int
	}{
		{"legacy-ten-reaches-toolchain-check", legacy, true, "capture_rust_toolchain_unqualified", 1},
		{"current-sixteen", current, false, "capture_owner_inputs_unqualified", 0},
		{"current-sixteen-with-legacy-metadata", currentBlobsWithLegacyMetadata, false, "capture_owner_inputs_unqualified", 0},
		{"legacy-ten-with-current-metadata", legacyBlobsWithCurrentMetadata, false, "capture_owner_inputs_unqualified", 0},
		{"current-blobs-on-the-ten-legacy-paths", samePaths, false, "capture_owner_inputs_unqualified", 0},
		{"one-current-blob-in-legacy-ten", changedLock, false, "capture_owner_inputs_unqualified", 0},
		{"legacy-with-unrelated-lock-sha", unrelatedLockSHA, false, "capture_owner_inputs_unqualified", 0},
		{"legacy-with-different-held-lock-digest", changedHeldLockSHA, false, "capture_owner_inputs_unqualified", 0},
		{"legacy-ten-in-current-namespace", legacyInCurrentNamespace, false, "capture_owner_inputs_unqualified", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if manifest, ok := unslopCapturedManifest(tc.inputs); ok != tc.manifestOK ||
				(ok && !unslopHex(manifest, 64)) || (!ok && manifest != "") {
				t.Errorf("input manifest accepted=%t, want %t", ok, tc.manifestOK)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			lease := &captureGenerationTestLease{syntheticUnslopFactoryLease(t)}
			lease.before = tc.inputs
			factory := lease.factory()
			factory.acquire = func(ctx context.Context, purpose unslopToolchainPurpose, roots rustToolchainRoots) (unslopProducerFactoryLease, error) {
				if _, err := lease.unslopFactoryTestLease.acquire(ctx, purpose, roots); err != nil {
					return nil, err
				}
				return lease, nil
			}

			var out bytes.Buffer
			code := runUnslopPurpose(ctx, []string{"--capture-unslop-release"}, &out, unslopPurposeRuntime{captureFactory: &factory})
			var result unslopCaptureResult
			if code != 1 || json.Unmarshal(out.Bytes(), &result) != nil || result.Reason != tc.reason ||
				result.Qualified || result.ReceiptPublished || result.Receipt != nil || result.DataAccessGranted || result.UpdatePerformed {
				t.Fatalf("generation check did not stop at the expected boundary: exit=%d reason=%q", code, result.Reason)
			}
			if lease.acquired != 1 || lease.observations != tc.observations || lease.starts != 0 ||
				lease.fixture.opens != 0 || lease.stages != 0 || lease.closes != 1 {
				t.Fatal("generation rejection advanced the worker or mishandled the fixture lease")
			}
		})
	}
}

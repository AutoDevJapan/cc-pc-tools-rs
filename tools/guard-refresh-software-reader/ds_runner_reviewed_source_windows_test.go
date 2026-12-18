//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDSRunnerReviewedSourceManifestRequiresCurrentLineagePin(t *testing.T) {
	pin := dsRunnerFixturePin([]byte("fixture payload"))
	current := dsRunnerManifest{
		Domain:           "task-runner-gha-capture-v1",
		RepositoryID:     1406818713,
		Source:           "ce05531d712ed2c464760f78d93985db58a36d17",
		SourceTree:       "34a2c6550c2f9a0ee0b6ee42182d6bbd507a6f4e",
		ModuleTree:       "d0d012463d11faec2b57efffc80e8c13366dd3fd",
		ProducerRevision: pin.Producer,
		RunID:            pin.RunID, RunAttempt: pin.Attempt, JobID: pin.JobID, CheckRunID: pin.CheckRunID,
		OutputName: "unattended-runner.exe", OutputBytes: 15, OutputSHA: pin.OutputSHA,
		SourceManifestSHA: pin.ProofSHA, RunnerToolchainSHA: pin.ProofSHA,
		CompileCommandSHA: pin.ProofSHA, RunnerImageSHA: pin.ProofSHA,
	}
	tests := []struct {
		name string
		edit func(*dsRunnerManifest)
		want bool
	}{
		{name: "reviewed-source", want: true},
		{name: "old-source-same-module", edit: func(m *dsRunnerManifest) {
			m.Source = "ea56c94fc2820dc349316d15bea38b7f1ae85595"
			m.SourceTree = "f9c9fce316d22f86517b7d766b7056ea0516fa29"
		}},
		{name: "old-commit", edit: func(m *dsRunnerManifest) {
			m.Source = "ea56c94fc2820dc349316d15bea38b7f1ae85595"
		}},
		{name: "old-tree", edit: func(m *dsRunnerManifest) {
			m.SourceTree = "f9c9fce316d22f86517b7d766b7056ea0516fa29"
		}},
		{name: "different-module-tree", edit: func(m *dsRunnerManifest) {
			m.ModuleTree = "34a2c6550c2f9a0ee0b6ee42182d6bbd507a6f4e"
		}},
		{name: "different-producer", edit: func(m *dsRunnerManifest) {
			m.ProducerRevision = "ea56c94fc2820dc349316d15bea38b7f1ae85595"
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			observed := current
			if tt.edit != nil {
				tt.edit(&observed)
			}
			if got := dsRunnerManifestMatches(observed, pin); got != tt.want {
				t.Fatalf("manifest match = %t, want %t", got, tt.want)
			}
		})
	}
}

// With no reviewed successor, reject before acquiring any owner credential.
func TestDSRunnerPendingCaptureStopsBeforeAuthority(t *testing.T) {
	if dsRunnerPinValid(dsRunnerCapturePin{}) {
		t.Fatal("the pending fixture unexpectedly contains a valid admission")
	}
	opened := false
	candidate, err := openDSRunnerCandidateWith(t.Context(), dsRunnerCapturePin{},
		func(context.Context, dsRunnerCapturePin) (*dsRunnerAuthority, error) {
			opened = true
			return nil, nil
		})
	if candidate != nil || opened || dsRunnerFailureReason(err) != "ds_runner_capture_not_bound" {
		t.Fatal("the missing capture reached owner authority")
	}
}

// The reader tests the authenticated request shape with a synthetic
// transport. The bytes of all five producer files come from this candidate.
func TestDSRunnerReviewedProducerAndSourceTree(t *testing.T) {
	pin := dsRunnerFixturePin([]byte("reviewed producer fixture"))
	pin.Producer = strings.Repeat("a", 40)
	const apiPath = "/repos/AutoDevJapan/cc-pc-tools-rs"
	comparePath := apiPath + "/compare/" + dsRunnerApprovedProducer + "..." + pin.Producer
	sourcePath := apiPath + "/git/commits/" + dsRunnerSource
	treePath := apiPath + "/git/trees/" + dsRunnerModuleTree
	type treeFile struct {
		Path string `json:"path"`
		Mode string `json:"mode"`
		Type string `json:"type"`
		SHA  string `json:"sha"`
		Size int64  `json:"size"`
	}
	files := make([]treeFile, len(dsRunnerInputPins))
	for i, input := range dsRunnerInputPins {
		files[i] = treeFile{Path: strings.TrimPrefix(input.Path, "unattended-runner/"),
			Mode: "100644", Type: "blob", SHA: input.Blob, Size: input.Size}
	}
	if len(files) != 185 || len(dsRunnerProducerFiles) != 5 {
		t.Fatal("the fixed producer or source scope changed")
	}
	encode := func(value any) []byte {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	documents := map[string][]byte{
		comparePath: encode(map[string]any{"status": "ahead",
			"base_commit":       map[string]string{"sha": dsRunnerApprovedProducer},
			"merge_base_commit": map[string]string{"sha": dsRunnerApprovedProducer}}),
		sourcePath: encode(map[string]any{"sha": dsRunnerSource, "tree": map[string]string{"sha": dsRunnerSourceTree}}),
	}
	for _, file := range dsRunnerProducerFiles {
		raw, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(file.Path)))
		if err != nil {
			t.Fatalf("cannot read reviewed producer file %s", file.Path)
		}
		// The API serves Git blob bytes even when a Windows checkout uses CRLF.
		if dsRunnerGitBlob(raw) != file.Blob {
			raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
		}
		documents[apiPath+"/contents/"+file.Path] = encode(map[string]any{
			"type": "file", "sha": file.Blob, "encoding": "base64", "content": base64.StdEncoding.EncodeToString(raw), "size": len(raw),
		})
	}
	for _, tc := range []struct {
		name string
		edit func([]treeFile) []treeFile
	}{
		{name: "all-five-producer-files-and-185-inputs"},
		{name: "missing-input", edit: func(f []treeFile) []treeFile { return f[:184] }},
		{name: "changed-blob", edit: func(f []treeFile) []treeFile { f[0].SHA = strings.Repeat("b", 40); return f }},
		{name: "changed-mode", edit: func(f []treeFile) []treeFile { f[0].Mode = "100755"; return f }},
		{name: "changed-size", edit: func(f []treeFile) []treeFile { f[0].Size++; return f }},
		{name: "duplicate-input", edit: func(f []treeFile) []treeFile { f[1] = f[0]; return f }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := append([]treeFile(nil), files...)
			if tc.edit != nil {
				candidate = tc.edit(candidate)
			}
			documents[treePath] = encode(map[string]any{"sha": dsRunnerModuleTree, "truncated": false, "tree": candidate})
			seen := make(map[string]bool)
			client := &http.Client{Transport: dsRunnerFixtureTransport(func(req *http.Request) (*http.Response, error) {
				raw, ok := documents[req.URL.Path]
				if !ok || seen[req.URL.Path] || !dsRunnerAllowed(req, pin) {
					t.Fatalf("unexpected fixed provenance request: %s", req.URL.Path)
				}
				seen[req.URL.Path] = true
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
					Body: io.NopCloser(bytes.NewReader(raw))}, nil
			})}
			err := dsRunnerVerifyProducerSource(t.Context(), client, pin)
			if len(seen) != len(documents) {
				t.Fatalf("provenance requests stopped before the module tree: %v", err)
			}
			if tc.edit == nil {
				if err != nil {
					t.Fatal(err)
				}
			} else if dsRunnerFailureReason(err) != "ds_runner_source_tree_mismatch" {
				t.Fatalf("changed inventory was not rejected at the source tree: %v", err)
			}
		})
	}
}

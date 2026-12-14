package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsManifestBindsTestedPairToSource(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "workspace")
	fixture := filepath.Join(dir, "shared-todo-capacity")
	testGit(t, dir, "init", "--template=", repo)
	testGit(t, repo, "commit", "--allow-empty", "-qm", "fixed source")
	revision := testGit(t, repo, "rev-parse", "HEAD")
	tree := testGit(t, repo, "rev-parse", "HEAD^{tree}")
	workflowRevision := strings.Repeat("e", 40)

	env := map[string]string{
		"GITHUB_WORKSPACE":          repo,
		"GITHUB_REPOSITORY":         "AutoDevJapan/cc-pc-tools-rs",
		"GITHUB_REPOSITORY_ID":      "1406818713",
		"GITHUB_JOB":                "shared-todo",
		"GITHUB_RUN_ID":             "123456789",
		"GITHUB_RUN_ATTEMPT":        "1",
		"GITHUB_WORKFLOW_REF":       "AutoDevJapan/cc-pc-tools-rs/.github/workflows/shared-todo-cloud.yml@refs/heads/main",
		"GITHUB_WORKFLOW_SHA":       workflowRevision,
		"RUNNER_TEMP":               dir,
		"CI_SOURCE_SHA":             revision,
		"TODO_CAPACITY_TEST_CLI":    filepath.Join(fixture, "cargo", "debug", "todo.exe"),
		"TODO_CAPACITY_TEST_BRIDGE": filepath.Join(fixture, "todo-cloud-bridge.exe"),
	}
	lookup := func(key string) string { return env[key] }
	cli := env["TODO_CAPACITY_TEST_CLI"]
	bridge := env["TODO_CAPACITY_TEST_BRIDGE"]
	if err := os.MkdirAll(filepath.Dir(cli), 0700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, cli, "tested CLI")
	writeTestFile(t, bridge, "tested bridge")
	testLog := filepath.Join(fixture, "capacity-test.jsonl")
	const results = "{\"Action\":\"run\",\"Package\":\"autodevjapan/shared-todo-cloud/internal/transport\",\"Test\":\"TestCapacityStatusRustUsesVerifiedCacheWithoutWriterSession/valid\"}\n" +
		"{\"Action\":\"pass\",\"Package\":\"autodevjapan/shared-todo-cloud/internal/transport\",\"Test\":\"TestCapacityStatusRustUsesVerifiedCacheWithoutWriterSession/valid\"}\n" +
		"{\"Action\":\"pass\",\"Package\":\"autodevjapan/shared-todo-cloud/internal/transport\",\"Test\":\"TestCapacityStatusRustUsesVerifiedCacheWithoutWriterSession\"}\n" +
		"{\"Action\":\"pass\",\"Package\":\"autodevjapan/shared-todo-cloud/internal/transport\"}\n"
	writeTestFile(t, testLog, results)

	var log bytes.Buffer
	if err := run("check-source", lookup, &log); err != nil || log.Len() != 0 {
		t.Fatalf("source check did not succeed silently: %v", err)
	}
	if err := run("capture", lookup, &log); err != nil {
		t.Fatal(err)
	}
	env["CAPACITY_INPUT_SHA256"] = strings.TrimSpace(log.String())
	log.Reset()
	final := filepath.Join(fixture, "windows-capacity-manifest.json")
	assertNoManifest := func() {
		t.Helper()
		if _, err := os.Stat(final); !os.IsNotExist(err) || log.Len() != 0 {
			t.Fatal("failure or capture produced final release evidence")
		}
	}
	assertNoManifest()

	t.Run("different checkout", func(t *testing.T) {
		testGit(t, repo, "commit", "--allow-empty", "-qm", "other source")
		if err := run("check-source", lookup, &log); err == nil {
			t.Fatal("accepted a checkout at the wrong commit before building")
		}
		if err := run("finalize", lookup, &log); err == nil {
			t.Fatal("accepted a checkout at the wrong commit")
		}
		env["CI_SOURCE_SHA"] = testGit(t, repo, "rev-parse", "HEAD")
		if err := run("finalize", lookup, &log); err == nil {
			t.Fatal("accepted pre-test hashes recorded for a different commit")
		}
		env["CI_SOURCE_SHA"] = revision
		testGit(t, repo, "checkout", "--detach", "-q", revision)
		assertNoManifest()
	})
	t.Run("run attempt changed", func(t *testing.T) {
		env["GITHUB_RUN_ATTEMPT"] = "2"
		if err := run("finalize", lookup, &log); err == nil {
			t.Fatal("accepted a capture from a different run attempt")
		}
		env["GITHUB_RUN_ATTEMPT"] = "1"
		assertNoManifest()
	})
	t.Run("working copy drift", func(t *testing.T) {
		changed := filepath.Join(repo, "extra-input.rs")
		writeTestFile(t, changed, "uncommitted build input")
		if err := run("finalize", lookup, &log); err == nil {
			t.Fatal("accepted a dirty checkout")
		}
		if err := os.Remove(changed); err != nil {
			t.Fatal(err)
		}
		assertNoManifest()
	})
	t.Run("missing bridge", func(t *testing.T) {
		if err := os.Remove(bridge); err != nil {
			t.Fatal(err)
		}
		if err := run("finalize", lookup, &log); err == nil {
			t.Fatal("accepted a single file")
		}
		writeTestFile(t, bridge, "tested bridge")
		assertNoManifest()
	})
	t.Run("CLI with same size but different bytes", func(t *testing.T) {
		writeTestFile(t, cli, "alteredCLI")
		if err := run("finalize", lookup, &log); err == nil {
			t.Fatal("accepted an altered CLI")
		}
		writeTestFile(t, cli, "tested CLI")
		assertNoManifest()
	})
	t.Run("wrong fixture input path", func(t *testing.T) {
		env["TODO_CAPACITY_TEST_BRIDGE"] = filepath.Join(fixture, "unrelated.exe")
		if err := run("finalize", lookup, &log); err == nil {
			t.Fatal("accepted another executable path")
		}
		env["TODO_CAPACITY_TEST_BRIDGE"] = bridge
		assertNoManifest()
	})
	t.Run("fixture skipped", func(t *testing.T) {
		writeTestFile(t, testLog, strings.Replace(results, "\"pass\"", "\"skip\"", 1))
		if err := run("finalize", lookup, &log); err == nil {
			t.Fatal("accepted a run without the representative fixture passing")
		}
		writeTestFile(t, testLog, results)
		assertNoManifest()
	})

	if err := run("finalize", lookup, &log); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(final)
	if err != nil {
		t.Fatal(err)
	}
	var actual manifest
	if err := json.Unmarshal(raw, &actual); err != nil {
		t.Fatal(err)
	}
	want := []fileDigest{
		{Name: "todo.exe", Bytes: 10, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("tested CLI")))},
		{Name: "todo-cloud-bridge.exe", Bytes: 13, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("tested bridge")))},
	}
	if actual.Revision != revision || actual.Tree != tree || actual.RunID != "123456789" ||
		actual.RunAttempt != "1" || actual.WorkflowSHA != workflowRevision || len(actual.Files) != len(want) ||
		actual.Files[0] != want[0] || actual.Files[1] != want[1] {
		t.Fatalf("manifest does not bind the source, run and both binaries: %+v", actual)
	}
	if actual.TestLogSHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(results))) {
		t.Fatal("manifest does not match the test output")
	}
	if actual.InputsSHA256 != env["CAPACITY_INPUT_SHA256"] {
		t.Fatal("manifest does not identify the pre-test capture")
	}
	if !strings.Contains(log.String(), fmt.Sprintf("shared_todo_windows_manifest_sha256=%x", sha256.Sum256(raw))) {
		t.Fatal("CI log does not identify the exact manifest bytes")
	}
	if !strings.Contains(log.String(), "shared_todo_windows_manifest="+string(raw)+"\n") {
		t.Fatal("CI log does not preserve the exact manifest bytes")
	}
	log.Reset()
	if err := run("finalize", lookup, &log); err == nil || log.Len() != 0 {
		t.Fatal("overwrote or republished an existing manifest")
	}

	t.Run("before upload", func(t *testing.T) {
		env["CAPACITY_MANIFEST_SHA256"] = fmt.Sprintf("%x", sha256.Sum256(raw))
		if err := run("preflight", lookup, &log); err != nil || log.Len() != 0 {
			t.Fatalf("preflight did not admit the tested files silently: %v", err)
		}
		for _, file := range []struct {
			name, path, mismatch string
		}{
			{"CLI", cli, "differ from the pre-test capture"},
			{"bridge", bridge, "differ from the pre-test capture"},
			{"manifest", final, "manifest differs from the finalized SHA-256"},
		} {
			t.Run(file.name, func(t *testing.T) {
				body, err := os.ReadFile(file.path)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { writeTestFile(t, file.path, string(body)) })
				if err := os.Remove(file.path); err != nil {
					t.Fatal(err)
				}
				if err := run("preflight", lookup, &log); !errors.Is(err, os.ErrNotExist) || log.Len() != 0 {
					t.Fatalf("missing %s was not rejected as missing: %v", file.name, err)
				}
				altered := append([]byte(nil), body...)
				altered[0] ^= 1
				writeTestFile(t, file.path, string(altered))
				if err := run("preflight", lookup, &log); err == nil || !strings.Contains(err.Error(), file.mismatch) || log.Len() != 0 {
					t.Fatalf("changed %s was not rejected as a digest mismatch: %v", file.name, err)
				}
			})
		}
	})

	t.Run("stored archive readback", func(t *testing.T) {
		tests := []struct {
			name             string
			omit             string
			alter            string
			badArchiveDigest bool
			want             string
		}{
			{name: "same tested pair"},
			{name: "missing bridge", omit: "todo-cloud-bridge.exe", want: "three files"},
			{name: "missing CLI", omit: "cargo/debug/todo.exe", want: "three files"},
			{name: "substituted bridge", alter: "todo-cloud-bridge.exe", want: "does not match manifest"},
			{name: "substituted CLI", alter: "cargo/debug/todo.exe", want: "does not match manifest"},
			{name: "substituted manifest", alter: "windows-capacity-manifest.json", want: "manifest digest mismatch"},
			{name: "wrong archive digest", badArchiveDigest: true, want: "archive digest mismatch"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				var blob bytes.Buffer
				archive := zip.NewWriter(&blob)
				for _, file := range []struct {
					name string
					body []byte
				}{
					{"cargo/debug/todo.exe", []byte("tested CLI")},
					{"todo-cloud-bridge.exe", []byte("tested bridge")},
					{"windows-capacity-manifest.json", raw},
				} {
					if file.name == tt.omit {
						continue
					}
					w, err := archive.Create(file.name)
					if err != nil {
						t.Fatal(err)
					}
					body := file.body
					if file.name == tt.alter {
						// Keep the byte count and write a valid ZIP entry.
						body = append([]byte(nil), body...)
						body[0] ^= 1
					}
					if _, err := w.Write(body); err != nil {
						t.Fatal(err)
					}
				}
				if err := archive.Close(); err != nil {
					t.Fatal(err)
				}
				env["CAPACITY_MANIFEST_SHA256"] = fmt.Sprintf("%x", sha256.Sum256(raw))
				env["CAPACITY_ARCHIVE_SHA256"] = fmt.Sprintf("%x", sha256.Sum256(blob.Bytes()))
				if tt.badArchiveDigest {
					env["CAPACITY_ARCHIVE_SHA256"] = strings.Repeat("1", 64)
				}
				writeTestFile(t, filepath.Join(fixture, "windows-capacity-artifact.zip"), blob.String())
				err := run("verify", lookup, &log)
				switch {
				case tt.want == "" && err != nil:
					t.Fatal(err)
				case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
					t.Fatalf("verify: %v, want error containing %q", err, tt.want)
				}
			})
		}
	})
}

func testGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeTestFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

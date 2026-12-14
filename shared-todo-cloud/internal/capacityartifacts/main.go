// Command capacityartifacts records the existing Windows capacity fixture inputs
// and makes a manifest only after the same inputs pass the fixture.
package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

const (
	manifestName = "windows-capacity-manifest.json"
	testLogName  = "capacity-test.jsonl"
	repository   = "AutoDevJapan/cc-pc-tools-rs"
	repositoryID = "1406818713"
	workflowPath = repository + "/.github/workflows/shared-todo-cloud.yml@"
)

var (
	gitSHA       = regexp.MustCompile("^[0-9a-f]{40}$")
	positiveID   = regexp.MustCompile("^[1-9][0-9]{0,19}$")
	fixtureFiles = [...]struct{ path, variable string }{
		{"cargo/debug/todo.exe", "TODO_CAPACITY_TEST_CLI"},
		{"todo-cloud-bridge.exe", "TODO_CAPACITY_TEST_BRIDGE"},
	}
)

type manifest struct {
	Schema        int          `json:"schema"`
	Repository    string       `json:"repository"`
	RepositoryID  string       `json:"repository_id"`
	Revision      string       `json:"revision"`
	Tree          string       `json:"tree"`
	WorkflowRef   string       `json:"workflow_ref"`
	WorkflowSHA   string       `json:"workflow_sha"`
	RunID         string       `json:"run_id"`
	RunAttempt    string       `json:"run_attempt"`
	Job           string       `json:"job"`
	Platform      string       `json:"platform"`
	Files         []fileDigest `json:"files"`
	InputsSHA256  string       `json:"inputs_sha256,omitempty"`
	TestLogSHA256 string       `json:"test_log_sha256,omitempty"`
}

type fileDigest struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

func main() {
	if len(os.Args) < 2 || (len(os.Args) != 2 && os.Args[1] != "handoff") {
		fmt.Fprintln(os.Stderr, "usage: capacityartifacts check-source|capture|finalize|preflight|verify")
		fmt.Fprintln(os.Stderr, "       capacityartifacts handoff RUN_ID ATTEMPT ARTIFACT_ID ZIP_PATH")
		os.Exit(2)
	}
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		fmt.Fprintln(os.Stderr, "capacityartifacts requires Windows amd64")
		os.Exit(1)
	}
	var err error
	if os.Args[1] == "handoff" {
		err = handoff(os.Args[2:], getActionsEvidence, os.Stdout)
	} else {
		err = run(os.Args[1], os.Getenv, os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "capacityartifacts:", err)
		os.Exit(1)
	}
}

func run(phase string, env func(string) string, out io.Writer) error {
	switch phase {
	case "check-source", "capture", "finalize", "preflight", "verify":
	default:
		return errors.New("expected check-source, capture, finalize, preflight or verify")
	}
	workspace, temp := env("GITHUB_WORKSPACE"), env("RUNNER_TEMP")
	if !filepath.IsAbs(workspace) || !filepath.IsAbs(temp) {
		return errors.New("checkout and runner temp must be absolute")
	}
	m, err := checkoutManifest(workspace, env)
	if err != nil || phase == "check-source" {
		return err
	}
	fixture := filepath.Join(temp, "shared-todo-capacity")
	root, err := os.OpenRoot(fixture)
	if err != nil {
		return err
	}
	defer root.Close()
	if phase == "verify" {
		return verifyArchive(root, env("CAPACITY_ARCHIVE_SHA256"), env("CAPACITY_MANIFEST_SHA256"))
	}

	for _, input := range fixtureFiles {
		if filepath.Clean(env(input.variable)) != filepath.Join(fixture, input.path) {
			return fmt.Errorf("%s does not identify the built fixture executable", input.variable)
		}
		digest, err := digestFile(root, input.path)
		if err != nil {
			return err
		}
		m.Files = append(m.Files, digest)
	}
	record, err := json.Marshal(m)
	if err != nil {
		return err
	}
	inputSHA := fmt.Sprintf("%x", sha256.Sum256(record))
	if phase == "capture" {
		_, err := fmt.Fprintln(out, inputSHA)
		return err
	}

	// Actions stores the pre-test digest as the capture step's output.
	if inputSHA != env("CAPACITY_INPUT_SHA256") {
		return errors.New("source, CI run or fixture executables differ from the pre-test capture")
	}
	if phase == "preflight" {
		digest, err := digestFile(root, manifestName)
		if err != nil {
			return fmt.Errorf("read manifest before upload: %w", err)
		}
		if digest.SHA256 != env("CAPACITY_MANIFEST_SHA256") {
			return errors.New("manifest differs from the finalized SHA-256")
		}
		return nil
	}
	m.InputsSHA256 = inputSHA
	m.TestLogSHA256, err = passedFixtureDigest(root)
	if err != nil {
		return err
	}
	record, err = json.Marshal(m)
	if err != nil {
		return err
	}
	if err := writeNew(root, manifestName, record); err != nil {
		return err
	}
	// The authenticated Actions run log retains the exact manifest and its digest.
	_, err = fmt.Fprintf(out, "shared_todo_windows_manifest_sha256=%x\nshared_todo_windows_manifest=%s\n", sha256.Sum256(record), record)
	return err
}

func checkoutManifest(workspace string, env func(string) string) (manifest, error) {
	m := manifest{
		Schema: 1, Repository: env("GITHUB_REPOSITORY"), RepositoryID: env("GITHUB_REPOSITORY_ID"),
		WorkflowRef: env("GITHUB_WORKFLOW_REF"), WorkflowSHA: env("GITHUB_WORKFLOW_SHA"),
		RunID: env("GITHUB_RUN_ID"), RunAttempt: env("GITHUB_RUN_ATTEMPT"), Job: env("GITHUB_JOB"),
		Platform: runtime.GOOS + "/" + runtime.GOARCH,
	}
	ref, ok := strings.CutPrefix(m.WorkflowRef, workflowPath)
	if m.Repository != repository || m.RepositoryID != repositoryID || !ok || ref == "" ||
		!gitSHA.MatchString(m.WorkflowSHA) || !positiveID.MatchString(m.RunID) ||
		!positiveID.MatchString(m.RunAttempt) || m.Job != "shared-todo" {
		return manifest{}, errors.New("invalid shared ToDo Actions run identity")
	}
	git := exec.Command("git", "--no-replace-objects", "-C", workspace, "show", "-s", "--no-show-signature", "--format=%H%n%T", "HEAD")
	raw, err := git.Output()
	if err != nil {
		return manifest{}, fmt.Errorf("read checkout identity: %w", err)
	}
	ids := strings.Fields(string(raw))
	if len(ids) != 2 || !gitSHA.MatchString(ids[0]) || !gitSHA.MatchString(ids[1]) || ids[0] != env("CI_SOURCE_SHA") {
		return manifest{}, errors.New("checkout differs from the admitted source revision")
	}
	status := exec.Command("git", "--no-replace-objects", "--no-optional-locks", "-C", workspace, "status", "--porcelain=v1", "--untracked-files=all")
	changes, err := status.Output()
	if err != nil {
		return manifest{}, fmt.Errorf("check checkout cleanliness: %w", err)
	}
	if len(changes) != 0 {
		return manifest{}, errors.New("checkout has uncommitted files")
	}
	m.Revision, m.Tree = ids[0], ids[1]
	return m, nil
}

func digestFile(root *os.Root, path string) (fileDigest, error) {
	entry, err := root.Lstat(path)
	if err != nil {
		return fileDigest{}, err
	}
	if !entry.Mode().IsRegular() || entry.Size() <= 0 {
		return fileDigest{}, fmt.Errorf("invalid fixture file %s", path)
	}
	f, err := root.Open(path)
	if err != nil {
		return fileDigest{}, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return fileDigest{}, err
	}
	if !os.SameFile(entry, stat) {
		return fileDigest{}, fmt.Errorf("fixture file replaced before reading %s", path)
	}
	digest := sha256.New()
	size, err := io.Copy(digest, f)
	if err != nil {
		return fileDigest{}, err
	}
	after, err := f.Stat()
	if err != nil {
		return fileDigest{}, err
	}
	if size != entry.Size() || size != after.Size() || !entry.ModTime().Equal(after.ModTime()) {
		return fileDigest{}, fmt.Errorf("fixture file changed while reading %s", path)
	}
	return fileDigest{Name: filepath.Base(path), Bytes: size, SHA256: fmt.Sprintf("%x", digest.Sum(nil))}, nil
}

func passedFixtureDigest(root *os.Root) (string, error) {
	f, err := root.Open(testLogName)
	if err != nil {
		return "", err
	}
	defer f.Close()
	digest := sha256.New()
	lines := bufio.NewScanner(io.TeeReader(f, digest))
	lines.Buffer(make([]byte, 4096), 1<<20)
	const transport = "autodevjapan/shared-todo-cloud/internal/transport"
	const fixture = "TestCapacityStatusRustUsesVerifiedCacheWithoutWriterSession"
	var representative, wholeFixture, packagePass int
	for lines.Scan() {
		var event struct{ Action, Package, Test string }
		if err := json.Unmarshal(lines.Bytes(), &event); err != nil {
			return "", errors.New("invalid Go test result")
		}
		if event.Action == "fail" || event.Action == "build-fail" {
			return "", errors.New("Go test did not succeed")
		}
		if event.Package != transport || event.Action != "pass" {
			continue
		}
		switch event.Test {
		case fixture + "/valid":
			representative++
		case fixture:
			wholeFixture++
		case "":
			packagePass++
		}
	}
	if err := lines.Err(); err != nil {
		return "", err
	}
	if representative != 1 || wholeFixture != 1 || packagePass != 1 {
		return "", errors.New("missing successful Windows capacity fixture results")
	}
	return fmt.Sprintf("%x", digest.Sum(nil)), nil
}

func writeNew(root *os.Root, name string, data []byte) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err := errors.Join(err, f.Close()); err != nil {
		return errors.Join(err, root.Remove(name))
	}
	return nil
}

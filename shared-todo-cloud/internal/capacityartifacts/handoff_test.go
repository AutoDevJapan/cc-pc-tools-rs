package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestWindowsArtifactHandoff(t *testing.T) {
	const jobsEndpoint = "actions/runs/123/attempts/2/jobs?per_page=100"
	const logsEndpoint = "actions/jobs/456/logs"
	const artifactEndpoint = "actions/artifacts/789"
	const jobFailure = "no successful Windows capacity job"
	const receiptMismatch = "does not match the Windows job readback"
	const artifactMismatch = "differs from the verified Windows readback"
	fullSequence := []string{jobsEndpoint, logsEndpoint, artifactEndpoint}
	body, manifestSHA := makeHandoffZIP(t)
	archiveSHA := fmt.Sprintf("%x", sha256.Sum256(body))
	otherSHA := strings.Repeat("d", 64)

	tests := []struct {
		name        string
		changeJob   func(*actionsJob)
		changeLog   func(string) string
		changeMeta  func(string) string
		changeZIP   func([]byte) []byte
		want        string
		wantFetches int
	}{
		{name: "matching completed Windows attempt", wantFetches: 3},
		{name: "Windows failed after readback", changeJob: func(job *actionsJob) { job.Conclusion = "failure" }, want: jobFailure, wantFetches: 1},
		{name: "Windows still running", changeJob: func(job *actionsJob) { job.Status = "in_progress" }, want: jobFailure, wantFetches: 1},
		{name: "Linux result cannot stand for Windows", changeJob: func(job *actionsJob) { job.Name = "shared-todo (ubuntu-24.04)" }, want: jobFailure, wantFetches: 1},
		{name: "job belongs to another run", changeJob: func(job *actionsJob) { job.RunID = "124" }, want: jobFailure, wantFetches: 1},
		{name: "job skipped readback", changeJob: func(job *actionsJob) { job.Steps[0].Conclusion = "skipped" }, want: "readback did not succeed", wantFetches: 1},
		{name: "readback from previous attempt", changeLog: replaceText(`"run_attempt":"2"`, `"run_attempt":"1"`), want: receiptMismatch, wantFetches: 2},
		{name: "wrong readback ID", changeLog: replaceText(`"artifact_id":"789"`, `"artifact_id":"790"`), want: receiptMismatch, wantFetches: 2},
		{name: "wrong readback ZIP hash", changeLog: replaceText(archiveSHA, otherSHA), want: artifactMismatch, wantFetches: 3},
		{name: "wrong readback manifest hash", changeLog: replaceText(manifestSHA, otherSHA), want: "manifest digest mismatch", wantFetches: 3},
		{name: "downloaded ZIP differs", changeZIP: func(body []byte) []byte { body[0] ^= 1; return body }, want: "archive digest mismatch", wantFetches: 3},
		{name: "downloaded ZIP is missing", changeZIP: func([]byte) []byte { return nil }, want: "open the ZIP to hand off", wantFetches: 3},
		{name: "only echoed script line", changeLog: func(log string) string { line, _, _ := strings.Cut(log, "\n"); return line }, want: "no verified artifact", wantFetches: 2},
		{name: "duplicate readback receipt", changeLog: func(log string) string { return log + log }, want: "ambiguous", wantFetches: 2},
		{name: "server returns another ID", changeMeta: replaceText(`"id":789`, `"id":790`), want: artifactMismatch, wantFetches: 3},
		{name: "server digest differs", changeMeta: replaceText(archiveSHA, otherSHA), want: artifactMismatch, wantFetches: 3},
		{name: "server artifact expired", changeMeta: replaceText(`"expired":false`, `"expired":true`), want: artifactMismatch, wantFetches: 3},
		{name: "server artifact comes from a PR", changeMeta: replaceText(`"head_branch":"main"`, `"head_branch":"pr-branch"`), want: artifactMismatch, wantFetches: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			revision := strings.Repeat("c", 40)
			receipt := verifiedArtifact{
				ID: "789", Name: "shared-todo-capacity-windows-" + revision + "-2", Revision: revision,
				RunID: "123", RunAttempt: "2", ExpiresAt: "2099-01-02T00:00:00Z",
				ArchiveSHA: archiveSHA, ManifestSHA: manifestSHA,
			}
			path := filepath.Join(t.TempDir(), archiveName)
			download := slices.Clone(body)
			if tt.changeZIP != nil {
				download = tt.changeZIP(download)
			}
			if download != nil {
				writeTestFile(t, path, string(download))
			}
			args := []string{receipt.RunID, receipt.RunAttempt, receipt.ID, path}
			job := actionsJob{
				ID: "456", RunID: "123", Name: windowsJobName, HeadSHA: revision,
				Status: "completed", Conclusion: "success",
				Steps: []actionsStep{{Name: readbackStepName, Status: "completed", Conclusion: "success"}},
			}
			if tt.changeJob != nil {
				tt.changeJob(&job)
			}
			jobJSON, err := json.Marshal(job)
			if err != nil {
				t.Fatal(err)
			}
			receiptJSON, err := json.Marshal(receipt)
			if err != nil {
				t.Fatal(err)
			}
			const stamp = "2026-12-15T01:02:03.1234567Z "
			log := stamp + "$verified = '" + readbackMarker + "' + ...\r\n" +
				stamp + "\x1b[36;1mRun the Windows fixture\x1b[0m\r\n" +
				stamp + readbackMarker + string(receiptJSON) + "\r\n"
			if tt.changeLog != nil {
				log = tt.changeLog(log)
			}
			metadata := fmt.Sprintf(`{"id":789,"name":%q,"digest":"sha256:%s","expired":false,"expires_at":%q,
"workflow_run":{"id":123,"repository_id":1406818713,"head_repository_id":1406818713,"head_branch":"main","head_sha":%q}}`,
				receipt.Name, receipt.ArchiveSHA, receipt.ExpiresAt, revision)
			if tt.changeMeta != nil {
				metadata = tt.changeMeta(metadata)
			}
			var calls []string
			get := func(endpoint string) ([]byte, error) {
				calls = append(calls, endpoint)
				switch endpoint {
				case jobsEndpoint:
					return fmt.Appendf(nil, `{"total_count":1,"jobs":[%s]}`, jobJSON), nil
				case logsEndpoint:
					return []byte(log), nil
				case artifactEndpoint:
					return []byte(metadata), nil
				default:
					return nil, fmt.Errorf("unexpected endpoint: %s", endpoint)
				}
			}
			var out bytes.Buffer
			err = handoff(args, get, &out)
			if !slices.Equal(calls, fullSequence[:tt.wantFetches]) {
				t.Fatalf("wrong evidence requests: %v", calls)
			}
			if tt.want != "" {
				if err == nil || !strings.Contains(err.Error(), tt.want) || out.Len() != 0 {
					t.Fatalf("expected rejection containing %q and no handoff: err=%v, out=%q", tt.want, err, out.String())
				}
				return
			}
			raw, ok := strings.CutPrefix(out.String(), "shared_todo_windows_artifact=")
			var result struct {
				verifiedArtifact
				JobID string `json:"windows_job_id"`
			}
			if err != nil || !ok || json.Unmarshal([]byte(raw), &result) != nil ||
				result.JobID != "456" || result.verifiedArtifact != receipt {
				t.Fatalf("missing exact handoff evidence: err=%v, out=%q", err, out.String())
			}
		})
	}
}

func replaceText(from, to string) func(string) string {
	return func(s string) string { return strings.Replace(s, from, to, 1) }
}

func makeHandoffZIP(t *testing.T) ([]byte, string) {
	t.Helper()
	binaries := [...]string{"tested CLI", "tested bridge"}
	m := manifest{Schema: 1}
	var body bytes.Buffer
	z := zip.NewWriter(&body)
	for i, input := range fixtureFiles {
		data := []byte(binaries[i])
		m.Files = append(m.Files, fileDigest{
			Name: filepath.Base(input.path), Bytes: int64(len(data)),
			SHA256: fmt.Sprintf("%x", sha256.Sum256(data)),
		})
		writeHandoffMember(t, z, input.path, data)
	}
	manifestBytes, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	writeHandoffMember(t, z, manifestName, manifestBytes)
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes(), fmt.Sprintf("%x", sha256.Sum256(manifestBytes))
}

func writeHandoffMember(t *testing.T, z *zip.Writer, name string, body []byte) {
	t.Helper()
	member, err := z.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := member.Write(body); err != nil {
		t.Fatal(err)
	}
}

func TestActionsEvidenceArgsAllowRawWindowsJobLog(t *testing.T) {
	for _, tt := range []struct {
		endpoint string
		rawLog   bool
	}{
		{"actions/jobs/456/logs", true},
		{"actions/jobs/not-a-job/logs", false},
		{"actions/runs/123/attempts/2/jobs?per_page=100", false},
		{"actions/artifacts/789", false},
	} {
		t.Run(tt.endpoint, func(t *testing.T) {
			args := actionsEvidenceArgs(tt.endpoint)
			want := []string{"api", "--hostname", "github.com", "--method", "GET"}
			if tt.rawLog {
				want = append(want, "--allow-escape-sequences")
			}
			want = append(want, "repos/"+repository+"/"+tt.endpoint)
			if !slices.Equal(args, want) {
				t.Fatalf("GitHub CLI arguments for %q: got %q, want %q", tt.endpoint, args, want)
			}
		})
	}
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	windowsJobName   = "shared-todo (windows-2025)"
	readbackStepName = "Verify the retained Windows capacity files"
	readbackMarker   = "shared_todo_windows_artifact_verified="
)

type actionsJob struct {
	ID         json.Number   `json:"id"`
	RunID      json.Number   `json:"run_id"`
	Name       string        `json:"name"`
	HeadSHA    string        `json:"head_sha"`
	Status     string        `json:"status"`
	Conclusion string        `json:"conclusion"`
	Steps      []actionsStep `json:"steps"`
}

type actionsStep struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

type verifiedArtifact struct {
	ID          string `json:"artifact_id"`
	Name        string `json:"name"`
	Revision    string `json:"revision"`
	RunID       string `json:"run_id"`
	RunAttempt  string `json:"run_attempt"`
	ExpiresAt   string `json:"expires_at"`
	ArchiveSHA  string `json:"archive_sha256"`
	ManifestSHA string `json:"manifest_sha256"`
}

func handoff(args []string, get func(string) ([]byte, error), out io.Writer) error {
	if len(args) != 4 || !positiveID.MatchString(args[0]) || !positiveID.MatchString(args[1]) ||
		!positiveID.MatchString(args[2]) || args[3] == "" {
		return errors.New("expected run ID, attempt, artifact ID and ZIP path")
	}
	runID, attempt, artifactID, zipPath := args[0], args[1], args[2], args[3]
	jobs, err := get(fmt.Sprintf("actions/runs/%s/attempts/%s/jobs?per_page=100", runID, attempt))
	if err != nil {
		return err
	}
	job, err := completedWindowsJob(jobs, runID)
	if err != nil {
		return err
	}
	log, err := get("actions/jobs/" + job.ID.String() + "/logs")
	if err != nil {
		return err
	}
	verified, err := verifiedArtifactFromLog(log)
	if err != nil {
		return err
	}
	artifactName := "shared-todo-capacity-windows-" + job.HeadSHA + "-" + attempt
	if verified.RunID != runID || verified.RunAttempt != attempt || verified.Revision != job.HeadSHA ||
		verified.Name != artifactName || verified.ID != artifactID ||
		!sha256Hex.MatchString(verified.ArchiveSHA) || !sha256Hex.MatchString(verified.ManifestSHA) {
		return errors.New("requested artifact does not match the Windows job readback")
	}
	metadata, err := get("actions/artifacts/" + artifactID)
	if err != nil {
		return err
	}
	if err := matchRetainedArtifact(metadata, verified); err != nil {
		return err
	}
	zipFile, err := os.Open(zipPath)
	if err != nil {
		return fmt.Errorf("open the ZIP to hand off: %w", err)
	}
	defer zipFile.Close()
	if err := verifyArchiveFile(zipFile, verified.ArchiveSHA, verified.ManifestSHA); err != nil {
		return fmt.Errorf("verify the ZIP to hand off: %w", err)
	}
	result := struct {
		verifiedArtifact
		WindowsJobID string `json:"windows_job_id"`
	}{verified, job.ID.String()}
	record, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "shared_todo_windows_artifact=%s\n", record)
	return err
}

func completedWindowsJob(data []byte, runID string) (actionsJob, error) {
	var list struct {
		Total int          `json:"total_count"`
		Jobs  []actionsJob `json:"jobs"`
	}
	if err := json.Unmarshal(data, &list); err != nil || list.Total != len(list.Jobs) {
		return actionsJob{}, errors.New("invalid or incomplete Actions job list")
	}
	var selected actionsJob
	for _, job := range list.Jobs {
		if job.Name != windowsJobName {
			continue
		}
		if selected.Name != "" {
			return actionsJob{}, errors.New("multiple Windows jobs in the requested attempt")
		}
		selected = job
	}
	if !positiveID.MatchString(selected.ID.String()) || selected.RunID.String() != runID ||
		!gitSHA.MatchString(selected.HeadSHA) ||
		selected.Status != "completed" || selected.Conclusion != "success" {
		return actionsJob{}, errors.New("requested attempt has no successful Windows capacity job")
	}
	var readbacks int
	for _, step := range selected.Steps {
		if step.Name == readbackStepName {
			if step.Status != "completed" || step.Conclusion != "success" {
				return actionsJob{}, errors.New("Windows artifact readback did not succeed")
			}
			readbacks++
		}
	}
	if readbacks != 1 {
		return actionsJob{}, errors.New("expected one successful Windows artifact readback step")
	}
	return selected, nil
}

func verifiedArtifactFromLog(log []byte) (verifiedArtifact, error) {
	var verified verifiedArtifact
	found := false
	for line := range strings.SplitSeq(string(log), "\n") {
		timestamp, message, _ := strings.Cut(line, " ")
		record, ok := strings.CutPrefix(strings.TrimSpace(message), readbackMarker)
		if !ok {
			continue
		}
		if _, err := time.Parse(time.RFC3339Nano, timestamp); err != nil {
			continue
		}
		if found || json.Unmarshal([]byte(record), &verified) != nil {
			return verifiedArtifact{}, errors.New("ambiguous or invalid Windows artifact readback")
		}
		found = true
	}
	if !found {
		return verifiedArtifact{}, errors.New("Windows job log has no verified artifact")
	}
	return verified, nil
}

func matchRetainedArtifact(data []byte, verified verifiedArtifact) error {
	var artifact struct {
		ID        json.Number `json:"id"`
		Name      string      `json:"name"`
		Digest    string      `json:"digest"`
		Expired   *bool       `json:"expired"`
		ExpiresAt string      `json:"expires_at"`
		Run       struct {
			ID               json.Number `json:"id"`
			RepositoryID     json.Number `json:"repository_id"`
			HeadRepositoryID json.Number `json:"head_repository_id"`
			HeadBranch       string      `json:"head_branch"`
			HeadSHA          string      `json:"head_sha"`
		} `json:"workflow_run"`
	}
	if err := json.Unmarshal(data, &artifact); err != nil {
		return errors.New("invalid retained artifact metadata")
	}
	recordedExpiry, err := time.Parse(time.RFC3339Nano, verified.ExpiresAt)
	if err != nil {
		return errors.New("invalid expiration in the Windows readback")
	}
	expiry, err := time.Parse(time.RFC3339Nano, artifact.ExpiresAt)
	if err != nil || !expiry.Equal(recordedExpiry) || !time.Now().Before(expiry) || artifact.Expired == nil || *artifact.Expired ||
		artifact.ID.String() != verified.ID || artifact.Name != verified.Name ||
		artifact.Digest != "sha256:"+verified.ArchiveSHA ||
		artifact.Run.ID.String() != verified.RunID || artifact.Run.HeadSHA != verified.Revision ||
		artifact.Run.HeadBranch != "main" || artifact.Run.RepositoryID.String() != repositoryID ||
		artifact.Run.HeadRepositoryID.String() != repositoryID {
		return errors.New("retained artifact differs from the verified Windows readback")
	}
	return nil
}

func getActionsEvidence(endpoint string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", actionsEvidenceArgs(endpoint)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	const maxEvidenceBytes = 32 << 20
	data, readErr := io.ReadAll(io.LimitReader(stdout, maxEvidenceBytes+1))
	if readErr != nil || len(data) > maxEvidenceBytes {
		cancel()
		_ = cmd.Wait()
		return nil, errors.New("cannot read bounded GitHub Actions evidence")
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("read GitHub Actions evidence for %s: %w", endpoint, err)
	}
	return data, nil
}

func actionsEvidenceArgs(endpoint string) []string {
	args := []string{"api", "--hostname", "github.com", "--method", "GET"}
	if jobPath, ok := strings.CutPrefix(endpoint, "actions/jobs/"); ok {
		if id, log := strings.CutSuffix(jobPath, "/logs"); log && positiveID.MatchString(id) {
			// Preserve the job log bytes inside the verifier's bounded stdout pipe.
			args = append(args, "--allow-escape-sequences")
		}
	}
	return append(args, "repos/"+repository+"/"+endpoint)
}

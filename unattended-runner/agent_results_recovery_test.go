package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAgentResultDelayedResponseIsPendingAndBoundedByParentDeadline(t *testing.T) {
	r, _ := fixture(t)
	p, _ := r.recordAgentResult(resultEvent())
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	r.Run = func(child context.Context, _ string, _ ...string) (string, error) {
		if _, ok := child.Deadline(); !ok {
			t.Fatal("delivery has no parent deadline")
		}
		cancel()
		<-child.Done()
		return "", child.Err()
	}
	started := time.Now()
	r.agentResultPhase(ctx, &Health{})
	if time.Since(started) > 2*time.Second {
		t.Fatal("parent waited beyond its finite deadline")
	}
	saved := r.mustAgentResult(t, p.ID)
	if saved.Verified != "" || saved.Attempts != 1 || saved.LastError != "delivery_unverified" || saved.NextAttempt == "" {
		t.Fatal("a delayed response was reported as delivered or erased")
	}
}

func TestAgentResultRepeatedWaitsAreDistinctNewTransitions(t *testing.T) {
	r, _ := fixture(t)
	r.JobsPath = filepath.Join(t.TempDir(), "jobs")
	r.AgentResultGuard = func(context.Context, string) bool { return true }
	e := resultEvent()
	e.Source = "codex_jobs"
	e.Child = "worker-3257"
	path := filepath.Join(r.JobsPath, e.Child, "job.json")
	save := func(status string, waiting bool) {
		t.Helper()
		v := map[string]any{"id": e.Child, "status": status}
		if waiting {
			v["work_wait_on"] = []int{17}
		}
		if publish(path, v) != nil {
			t.Fatal("fixture")
		}
	}
	save("running", false)
	if err := r.watchAgentResult(e); err != nil {
		t.Fatal(err)
	}
	save("queued", true)
	r.observeAgentResults(context.Background(), &Health{})
	save("running", false)
	r.observeAgentResults(context.Background(), &Health{})
	save("queued", true)
	r.observeAgentResults(context.Background(), &Health{})
	files, _ := agentResultFiles(r.Config.Home, "records")
	if len(files) != 2 {
		t.Fatalf("new wait collapsed into an old transition: %d", len(files))
	}
}

func TestAgentResultExternalWaitHasFiniteParentResultDeadline(t *testing.T) {
	r, _ := fixture(t)
	r.JobsPath = filepath.Join(t.TempDir(), "jobs")
	r.AgentResultGuard = func(context.Context, string) bool { return true }
	e := resultEvent()
	e.Source = "codex_jobs"
	e.Child = "worker-3257"
	path := filepath.Join(r.JobsPath, e.Child, "job.json")
	if publish(path, map[string]any{"id": e.Child, "status": "running"}) != nil {
		t.Fatal("fixture")
	}
	before, _ := os.ReadFile(path)
	if r.watchAgentResult(e) != nil {
		t.Fatal("watch")
	}
	now := r.Now().Add(2 * time.Hour)
	r.Now = func() time.Time { return now }
	r.observeAgentResults(context.Background(), &Health{})
	files, _ := agentResultFiles(r.Config.Home, "records")
	if len(files) != 1 || r.mustAgentResult(t, files[0]).Event.Reason != "result_wait_limit" {
		t.Fatal("parent waited without a finite result")
	}
	r.observeAgentResults(context.Background(), &Health{})
	again, _ := agentResultFiles(r.Config.Home, "records")
	after, _ := os.ReadFile(path)
	if len(again) != 1 || string(before) != string(after) {
		t.Fatal("deadline repeated a notice or changed the worker")
	}
}

func TestAgentResultObservationRefusalReturnsUnknownOnceWithoutRewritingChild(t *testing.T) {
	r, _ := fixture(t)
	r.JobsPath = filepath.Join(t.TempDir(), "jobs")
	allow := true
	r.AgentResultGuard = func(context.Context, string) bool { return allow }
	e := resultEvent()
	e.Source = "codex_jobs"
	e.Child = "worker-3257"
	path := filepath.Join(r.JobsPath, e.Child, "job.json")
	if publish(path, map[string]any{"id": e.Child, "status": "running"}) != nil {
		t.Fatal("fixture")
	}
	before, _ := os.ReadFile(path)
	if err := r.watchAgentResult(e); err != nil {
		t.Fatal(err)
	}
	allow = false
	for range 2 {
		r.observeAgentResults(context.Background(), &Health{})
	}
	files, _ := agentResultFiles(r.Config.Home, "records")
	if len(files) != 1 {
		t.Fatal("observation failure not returned once")
	}
	p := r.mustAgentResult(t, files[0])
	if p.Event.State != "unverified" || p.Event.Reason != "observation_unavailable" {
		t.Fatal("observation refusal was made a child failure")
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("observer changed child state")
	}
}

func TestAgentResultDrainKeepsObservedFailureAcrossJobGenerations(t *testing.T) {
	r, _ := fixture(t)
	r.JobsPath = filepath.Join(t.TempDir(), "jobs")
	r.AgentResultGuard = func(context.Context, string) bool { return true }
	event := resultEvent()
	event.Source, event.Child = "codex_jobs", "worker-3257"
	path := filepath.Join(r.JobsPath, event.Child, "job.json")
	saveJob := func(job map[string]any) {
		t.Helper()
		job["id"] = event.Child
		if err := publish(path, job); err != nil {
			t.Fatal(err)
		}
	}
	saveJob(map[string]any{"status": "running", "attempt": 1})
	if err := r.watchAgentResult(event); err != nil {
		t.Fatal(err)
	}
	watchID := agentWatchID(event)
	saveJob(map[string]any{
		"status": "failed", "attempt": 1, "finished_at": r.Now().Format(time.RFC3339Nano),
		"last_message": "保存済みの原文", "source_url": "https://example.invalid/failed", "signature": "first-fixture-signature",
	})
	failedInput, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	signature, _, _, _, _, err := r.agentWatchSnapshot(context.Background(), event)
	if err != nil {
		t.Fatal(err)
	}
	event.State, event.Reason, event.Remaining = "failed", "execution_failed", "unverified"
	event.Transition = "observed-1-" + signature[:32]
	id := agentResultID(event)
	r.formatAgentResult = func(context.Context, string) (string, error) {
		return "", errAgentResultFormat
	}
	r.Run = func(context.Context, string, ...string) (string, error) {
		t.Fatal("drain tried to deliver before formatting succeeded")
		return "", nil
	}
	r.agentResultPhase(context.Background(), &Health{})
	if _, err := os.Stat(r.agentResultPath(id)); !os.IsNotExist(err) {
		t.Fatalf("failed formatting left a formal receipt: %v", err)
	}
	var watch agentResultWatch
	if err := readJSON(r.agentWatchPath(watchID), 1<<20, &watch); err != nil || watch.Closed ||
		watch.PendingTerminal == nil || watch.PendingTerminal.Event != event || watch.PendingTerminal.Signature != signature {
		t.Fatalf("observed failure was not preserved before formatting: %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != string(failedInput) {
		t.Fatalf("drain changed the failed attempt input: %v", err)
	}
	saveJob(map[string]any{
		"status": "succeeded", "attempt": 2, "last_message": "状態: 完了\n保存済みの原文",
		"source_url": "https://example.invalid/result", "signature": "original-fixture-signature",
	})
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	formatCalls, sendCalls := 0, 0
	var sentBody string
	restarted := &Runner{
		Config: r.Config, State: r.State, Now: r.Now, JobsPath: r.JobsPath,
		AgentResultGuard: func(context.Context, string) bool {
			t.Fatal("drain reread a job with a saved terminal observation")
			return false
		},
		formatAgentResult: func(_ context.Context, text string) (string, error) {
			formatCalls++
			return text, nil
		},
		Run: func(_ context.Context, sender string, args ...string) (string, error) {
			sendCalls++
			expected := "conversation-log-" + bytesHash([]byte("agent-result-" + id[:40]))[:32]
			if sender != conversationSender || args[0] != "recovery-log" || argValue(args, "--request-id") != expected || argValue(args, "--thread") != event.Thread {
				t.Fatalf("the observed failure lost its ordinary delivery ID or destination: %v", args)
			}
			body, err := os.ReadFile(argValue(args, "--body-file"))
			if err != nil {
				t.Fatal(err)
			}
			if sendCalls > 1 && sentBody != string(body) {
				t.Fatal("delivery retry changed the finalized body")
			}
			sentBody = string(body)
			return "", errors.New("fixture lost the send response")
		},
	}
	restarted.agentResultPhase(context.Background(), &Health{})
	if receipt := restarted.mustAgentResult(t, id); receipt.Event != event || receipt.Body == "" || receipt.Body != sentBody || receipt.Verified != "" {
		t.Fatalf("later generation displaced the observed failure: %#v", receipt)
	}
	if formatCalls != 1 || sendCalls != 1 {
		t.Fatalf("observed failure was not formatted and attempted once: format=%d send=%d", formatCalls, sendCalls)
	}
	now := r.Now().Add(time.Hour)
	restarted.Now = func() time.Time { return now }
	restarted.agentResultPhase(context.Background(), &Health{})
	if formatCalls != 1 || sendCalls != 2 {
		t.Fatalf("delivery retry did not reuse the saved result: format=%d send=%d", formatCalls, sendCalls)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatalf("drain changed the producer input: %v", err)
	}
}

func TestAgentResultOrdinarySenderKeepsOnePostWhenResponseIsLost(t *testing.T) {
	r, _ := fixture(t)
	p, _ := r.recordAgentResult(resultEvent())
	posts := map[string]string{}
	first := true
	attempts := 0
	r.Run = func(_ context.Context, _ string, args ...string) (string, error) {
		attempts++
		key := argValue(args, "--request-id")
		if key == "" || argValue(args, "--thread") != p.Event.Thread {
			t.Fatal("normal stable delivery ID or silent source route lost")
		}
		posts[key] = "721"
		if first {
			first = false
			return "", errors.New("response lost after normal sender posted")
		}
		b, _ := json.Marshal(map[string]any{"domain": "new-owner-recovery-messages", "delivery": "verified", "thread_id": "610", "message_id": posts[key]})
		return string(b), nil
	}
	server(t, r, func(w http.ResponseWriter, q *http.Request) {
		m := resultReadback(r, p, false)
		m["id"] = "721"
		respond(w, m)
	})
	now := r.Now()
	r.Now = func() time.Time { return now }
	r.agentResultPhase(context.Background(), &Health{})
	if r.mustAgentResult(t, p.ID).Verified != "" {
		t.Fatal("reservation treated as delivery")
	}
	now = now.Add(time.Hour)
	restarted := *r
	restarted.agentResultPhase(context.Background(), &Health{})
	if len(posts) != 1 || attempts != 2 || restarted.mustAgentResult(t, p.ID).Message != "721" {
		t.Fatal("lost response did not use ordinary idempotent sender")
	}
}

func TestAgentResultCursorReachesPendingAfterCompletedHistory(t *testing.T) {
	r, _ := fixture(t)
	for i := 0; i < 20; i++ {
		e := resultEvent()
		e.Transition = string(rune('a'+i)) + "-transition"
		p, err := r.recordAgentResult(e)
		if err != nil {
			t.Fatal(err)
		}
		p.Verified = r.Now().Format(time.RFC3339Nano)
		if publish(r.agentResultPath(p.ID), p) != nil {
			t.Fatal("fixture")
		}
	}
	pending, _ := r.recordAgentResult(resultEvent())
	calls := 0
	r.Run = func(context.Context, string, ...string) (string, error) {
		calls++
		return "", errors.New("finite failure")
	}
	for range 3 {
		r.agentResultPhase(context.Background(), &Health{})
	}
	if calls != 1 || r.mustAgentResult(t, pending.ID).Attempts != 1 {
		t.Fatal("old records starved pending delivery")
	}
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAgentResultDelayedResponseIsPendingAndBoundedByParentDeadline(t *testing.T) {
	r, _ := fixture(t)
	p, _ := r.recordAgentResult(resultEvent())
	ctx, cancel := context.WithCancel(context.Background())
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

func TestAgentResultDeliveryHasTimeAfterSlowWatches(t *testing.T) {
	r, _ := fixture(t)
	event := resultEvent()
	if _, err := r.recordAgentResult(event); err != nil {
		t.Fatal(err)
	}
	watch := event
	watch.Source, watch.Child = "codex_jobs", "slow-worker"
	r.JobsPath = t.TempDir()
	r.AgentResultGuard = func(context.Context, string) bool { return true }
	if err := publish(filepath.Join(r.JobsPath, watch.Child, "job.json"), map[string]string{"id": watch.Child, "status": "running"}); err != nil {
		t.Fatal(err)
	}
	if err := r.watchAgentResult(watch); err != nil {
		t.Fatal(err)
	}
	observed, attempted := false, false
	r.AgentResultGuard = func(ctx context.Context, _ string) bool {
		observed = true
		<-ctx.Done()
		return false
	}
	r.Run = func(ctx context.Context, _ string, args ...string) (string, error) {
		if !observed || ctx.Err() != nil || args[0] != "recovery-log" || argValue(args, "--thread") != event.Thread {
			t.Fatalf("delivery reused the exhausted observation deadline or wrong route: %v %v", ctx.Err(), args)
		}
		attempted = true
		return "", errors.New("fixture sender deferred")
	}
	ctx, cancel := context.WithTimeout(context.Background(), agentResultMinimumSendBudget+1200*time.Millisecond)
	defer cancel()
	r.agentResultPhase(ctx, &Health{})
	if !attempted || r.mustAgentResult(t, agentResultID(event)).Attempts != 1 {
		t.Fatal("slow observations starved a received report")
	}
}

func TestAgentResultShortDeadlineDoesNotConsumeRetry(t *testing.T) {
	r, _ := fixture(t)
	receipt, err := r.recordAgentResult(resultEvent())
	if err != nil {
		t.Fatal(err)
	}
	r.Run = func(context.Context, string, ...string) (string, error) {
		t.Fatal("short deadline spent a delivery attempt")
		return "", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), agentResultMinimumSendBudget-time.Second)
	defer cancel()
	h := Health{}
	r.agentResultPhase(ctx, &h)
	if got := r.mustAgentResult(t, receipt.ID); got != receipt {
		t.Fatal("short deadline changed the saved receipt")
	}
	if len(h.Errors) != 1 || h.Errors[0] != "agent_result_delivery_budget_deferred" {
		t.Fatalf("result budget exhaustion was not recorded: %v", h.Errors)
	}
}

func TestAgentResultStandaloneDrainAllowsFullFormatterBudget(t *testing.T) {
	r, _ := fixture(t)
	r.JobsPath = t.TempDir()
	r.AgentResultGuard = func(context.Context, string) bool { return true }
	e := resultEvent()
	e.Source, e.Child = "codex_jobs", "worker-slow-format"
	path := filepath.Join(r.JobsPath, e.Child, "job.json")
	if err := publish(path, map[string]string{"id": e.Child, "status": "running"}); err != nil {
		t.Fatal(err)
	}
	if err := r.watchAgentResult(e); err != nil {
		t.Fatal(err)
	}
	if err := publish(path, map[string]string{"id": e.Child, "status": "failed"}); err != nil {
		t.Fatal(err)
	}
	r.formatAgentResult = func(ctx context.Context, text string) (string, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) < agentResultFormatBudget {
			return "", errors.New("standalone drain left too little time to format the terminal result")
		}
		return text, nil
	}
	r.Run = func(context.Context, string, ...string) (string, error) {
		return "", errors.New("fixture deferred the delivery")
	}
	r.agentResultPhase(context.Background(), &Health{})
	var closed agentResultWatch
	archive := filepath.Join(r.Config.Home, "agent-results", "closed-watches", agentWatchID(e)+".json")
	if err := readJSON(archive, maxState, &closed); err != nil || !closed.Closed {
		t.Fatalf("standalone drain did not finalize the terminal receipt: %v", err)
	}
}

func TestAgentResultPhaseRetriesWatchDeferredByObservationDeadline(t *testing.T) {
	r, _ := fixture(t)
	r.JobsPath = t.TempDir()
	r.AgentResultGuard = func(context.Context, string) bool { return true }
	children := make(map[string]string)
	for _, child := range []string{"worker-one", "worker-two"} {
		e := resultEvent()
		e.Source, e.Child = "codex_jobs", child
		if err := publish(filepath.Join(r.JobsPath, child, "job.json"), map[string]string{"id": child, "status": "running"}); err != nil {
			t.Fatal(err)
		}
		if err := r.watchAgentResult(e); err != nil {
			t.Fatal(err)
		}
		children[agentWatchID(e)] = child
	}
	ordered, err := r.agentResultSlice("watches", 2)
	if err != nil || len(ordered) != 2 {
		t.Fatalf("watch setup failed: %v", err)
	}
	first, second := children[ordered[0]], children[ordered[1]]
	var observed []string
	r.AgentResultGuard = func(ctx context.Context, path string) bool {
		child := filepath.Base(filepath.Dir(path))
		observed = append(observed, child)
		if child == first || len(observed) == 2 {
			timer := time.NewTimer(600 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-ctx.Done():
				return false
			}
		}
		return ctx.Err() == nil
	}
	path := filepath.Join(r.Config.Home, "agent-results", "watches-cursor.json")
	for i, want := range ordered {
		ctx, cancel := context.WithTimeout(context.Background(), agentResultMinimumSendBudget+agentResultObservationSlack+time.Second)
		r.agentResultPhase(ctx, &Health{})
		cancel()
		if i == 0 {
			var cursor string
			if err := readJSON(path, 1024, &cursor); err != nil || cursor != want {
				t.Fatalf("watch skipped when the first tick ran out of time: %v", err)
			}
		}
	}
	if len(observed) != 4 || observed[0] != first || observed[1] != second || observed[2] != second || observed[3] != first {
		t.Fatalf("next tick did not start with the deferred watch: %v", observed)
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

func TestAgentResultDrainKeepsTerminalItemsWhenReceiptPublicationFails(t *testing.T) {
	r, _ := fixture(t)
	r.JobsPath = t.TempDir()
	r.AgentResultGuard = func(context.Context, string) bool { return true }
	e := resultEvent()
	e.Source, e.Child = "codex_jobs", "worker-with-items"
	jobPath := filepath.Join(r.JobsPath, e.Child, "job.json")
	if err := publish(jobPath, map[string]string{"id": e.Child, "status": "running"}); err != nil {
		t.Fatal(err)
	}
	if err := r.watchAgentResult(e); err != nil {
		t.Fatal(err)
	}
	item := AgentDeferredItem{ID: "one-output", Kind: "build_output", Transition: "first-hold", Reason: "cleanup_busy", Scope: "unknown", Next: "owner_decision", OwnerRequired: true,
		OwnerQuestion: AgentOwnerQuestion{Question: "保留しますか？", ChoiceA: "原文を維持", ChoiceB: "次の作業を確認", URL: "https://discord.com/channels/100/610/711"}}
	if err := publish(jobPath, map[string]any{"id": e.Child, "status": "failed", "attempt": 1, "item_deferred": []AgentDeferredItem{item, {ID: "invalid"}}}); err != nil {
		t.Fatal(err)
	}
	itemEvent := agentDeferredEvent(e, item)
	itemID := agentResultID(itemEvent)
	notice := e
	notice.Transition, notice.State, notice.Reason = "invalid-item-progress", "unverified", "item_progress_invalid"
	notice.Remaining, notice.Next = "unverified", "review_result"
	noticeID := agentResultID(notice)
	// Block the two receipts. The watch can still persist independently.
	blocked := r.agentResultPath(itemID)
	blockedNotice := r.agentResultPath(noticeID)
	if err := os.MkdirAll(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(blockedNotice, 0700); err != nil {
		t.Fatal(err)
	}
	r.formatAgentResult = func(context.Context, string) (string, error) { return "", errAgentResultFormat }
	r.observeAgentResults(context.Background(), &Health{})
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(blockedNotice); err != nil {
		t.Fatal(err)
	}
	if err := publish(jobPath, map[string]string{"id": e.Child, "status": "succeeded", "attempt": "2", "last_message": "状態: 完了"}); err != nil {
		t.Fatal(err)
	}
	r.AgentResultGuard = func(context.Context, string) bool {
		t.Fatal("pending terminal reread the producer")
		return false
	}
	r.formatAgentResult = func(_ context.Context, text string) (string, error) { return text, nil }
	r.observeAgentResults(context.Background(), &Health{})
	itemReceipt := r.mustAgentResult(t, itemID)
	if itemReceipt.Event != itemEvent || !strings.Contains(itemReceipt.Body, item.OwnerQuestion.URL) {
		t.Fatal("recovered item changed the receipt or original question URL")
	}
	if diagnostic := r.mustAgentResult(t, noticeID); diagnostic.Event != notice {
		t.Fatal("recovered diagnostic changed identity")
	}
	var archived agentResultWatch
	path := filepath.Join(r.Config.Home, "agent-results", "closed-watches", agentWatchID(e)+".json")
	if err := readJSON(path, maxState, &archived); err != nil || !archived.Closed || archived.PendingTerminal != nil {
		t.Fatalf("watch was not archived after both records were stored: %v", err)
	}
}

func TestAgentResultChangedTerminalItemPreservesReceiptAndClosesWatch(t *testing.T) {
	r, _ := fixture(t)
	r.JobsPath = t.TempDir()
	r.AgentResultGuard = func(context.Context, string) bool { return true }
	e := resultEvent()
	e.Source, e.Child = "codex_jobs", "worker-changing-item"
	path := filepath.Join(r.JobsPath, e.Child, "job.json")
	if err := publish(path, map[string]string{"id": e.Child, "status": "running"}); err != nil {
		t.Fatal(err)
	}
	if err := r.watchAgentResult(e); err != nil {
		t.Fatal(err)
	}
	item := AgentDeferredItem{ID: "one-output", Kind: "build_output", Transition: "first-hold", Reason: "cleanup_busy", Scope: "complete", Bytes: 100, Next: "review_result"}
	if err := publish(path, map[string]any{"id": e.Child, "status": "running", "item_deferred": []AgentDeferredItem{item}}); err != nil {
		t.Fatal(err)
	}
	r.observeAgentResults(context.Background(), &Health{})
	originalEvent := agentDeferredEvent(e, item)
	original := r.mustAgentResult(t, agentResultID(originalEvent))
	item.Bytes = 200
	if err := publish(path, map[string]any{"id": e.Child, "status": "failed", "item_deferred": []AgentDeferredItem{item}}); err != nil {
		t.Fatal(err)
	}
	signature, _, _, _, _, err := r.agentWatchSnapshot(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	r.observeAgentResults(context.Background(), &Health{})
	if got := r.mustAgentResult(t, original.ID); got != original {
		t.Fatal("conflicting item rewrote the original receipt")
	}
	notice := e
	notice.Transition = "invalid-item-progress"
	if diagnostic := r.mustAgentResult(t, agentResultID(notice)); diagnostic.Event.Reason != "item_progress_invalid" {
		t.Fatal("conflicting item did not create the existing diagnostic")
	}
	terminal := (agentResultWatch{Event: e, Generation: 1}).observedResult(signature, "failed", "execution_failed")
	if got := r.mustAgentResult(t, agentResultID(terminal)); got.Event != terminal {
		t.Fatal("conflicting item changed the terminal receipt")
	}
	var closed agentResultWatch
	archive := filepath.Join(r.Config.Home, "agent-results", "closed-watches", agentWatchID(e)+".json")
	if err := readJSON(archive, maxState, &closed); err != nil || !closed.Closed {
		t.Fatalf("conflicting item prevented watch closure: %v", err)
	}
}

func TestAgentResultOrdinarySenderKeepsOnePostWhenResponseIsLost(t *testing.T) {
	r, _ := fixture(t)
	formatCalls := 0
	r.formatAgentResult = func(_ context.Context, body string) (string, error) {
		formatCalls++
		return strings.Replace(body, "担当の結果を親へ返しました", "担当の結果を親へ報告しました", 1), nil
	}
	event := resultEvent()
	p, err := r.recordAgentResult(event)
	if err != nil || !strings.Contains(p.Body, "担当の結果を親へ報告しました") {
		t.Fatalf("record did not freeze its formatted prose: %v", err)
	}
	posts := map[string]string{}
	first := true
	attempts := 0
	r.Run = func(_ context.Context, _ string, args ...string) (string, error) {
		attempts++
		key := argValue(args, "--request-id")
		if key == "" || argValue(args, "--thread") != p.Event.Thread {
			t.Fatal("normal stable delivery ID or silent source route lost")
		}
		body, readErr := os.ReadFile(argValue(args, "--body-file"))
		if len(args) == 0 || args[0] != "recovery-log" || readErr != nil || string(body) != p.Body {
			t.Fatal("ordinary sender did not receive the frozen body", readErr)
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
	var out strings.Builder
	load := func() (*Runner, func(), error) { return r, func() {}, nil }
	if code := conversationReceiverCLIWith(nil, &out, load); code != 0 || attempts != 0 {
		t.Fatalf("receive-only tick attempted delivery: %d %s", code, &out)
	}
	resultHealth := filepath.Join(r.Config.Home, "agent-result-drain-health.json")
	if _, err := os.Stat(resultHealth); !os.IsNotExist(err) {
		t.Fatalf("receive-only tick wrote result health: %v", err)
	}
	args := []string{"--drain-agent-results"}
	out.Reset()
	if code := conversationReceiverCLIWith(args, &out, load); code != 1 || attempts != 1 {
		t.Fatalf("lost delivery response was not reported: %d %s", code, &out)
	}
	if saved := r.mustAgentResult(t, p.ID); saved.Verified != "" || saved.NextAttempt == "" {
		t.Fatal("failed delivery was lost or incorrectly verified")
	}
	var report struct{ Errors []string }
	if err := readJSON(resultHealth, maxState, &report); err != nil || len(report.Errors) != 1 || report.Errors[0] != "agent_result_delivery_deferred" {
		t.Fatalf("failure missing from result health: %+v %v", report, err)
	}
	now = now.Add(time.Hour)
	restarted := *r
	reload := func() (*Runner, func(), error) { return &restarted, func() {}, nil }
	out.Reset()
	if code := conversationReceiverCLIWith(args, &out, reload); code != 0 || len(posts) != 1 || attempts != 2 || formatCalls != 1 {
		t.Fatalf("retry did not reuse the durable report: %d %s", code, &out)
	}
	var archived AgentResultRecord
	archive := filepath.Join(r.Config.Home, "agent-results", "verified", p.ID+".json")
	if err := readJSON(archive, maxState, &archived); err != nil || archived.Message != "721" || archived.Body != p.Body || archived.Event != event {
		t.Fatalf("delivery did not retain the original receipt and body: %v", err)
	}
	out.Reset()
	if code := conversationReceiverCLIWith(args, &out, reload); code != 0 || attempts != 2 {
		t.Fatalf("verified history was sent again: %d %s", code, &out)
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

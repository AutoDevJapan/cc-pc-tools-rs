package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentResultFormatsOnlyNewFinalReportProse(t *testing.T) {
	r, _ := fixture(t)
	event := resultEvent()
	event.OwnerRequired = true
	event.Next = "owner_decision"
	event.OwnerQuestion = AgentOwnerQuestion{
		Question: "CLIの2.4.1版を使いますか？",
		ChoiceA:  "CLIの2.4.1版を使います。",
		ChoiceB:  "CLIの2.4.2版を使います。",
		URL:      "https://discord.com/channels/100/610/711",
	}
	event.PrivateRef = filepath.Join(r.Config.Home, "source.json")
	original := []byte("保存済みの署名付き結果")
	if err := os.WriteFile(event.PrivateRef, original, 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	r.formatAgentResult = func(_ context.Context, text string) (string, error) {
		calls++
		for _, protected := range []string{event.OwnerQuestion.Question, event.OwnerQuestion.ChoiceA, event.OwnerQuestion.ChoiceB, event.OwnerQuestion.URL, event.PrivateRef, "結果記録:", "状態:"} {
			if strings.Contains(text, protected) {
				t.Fatalf("protected input reached formatter: %q", protected)
			}
		}
		return strings.Replace(text, "担当の結果を親へ返しました", "担当の結果を親へ報告しました", 1), nil
	}

	record, err := r.recordAgentResult(event)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || record.Event != event || record.ID != agentResultID(event) || !record.NotifyOwner {
		t.Fatal("formatting changed parent receipt identity or notification authority")
	}
	ownerText := "回答が必要：" + event.OwnerQuestion.Question + "\n a: " + event.OwnerQuestion.ChoiceA + "\n b: " + event.OwnerQuestion.ChoiceB + "\n回答先: <" + event.OwnerQuestion.URL + ">\n"
	if !strings.HasPrefix(record.Body, ownerText) || !strings.Contains(record.Body, "担当の結果を親へ報告しました") || !strings.HasSuffix(record.Body, "-# 結果記録: "+record.ID[:40]) {
		t.Fatalf("incorrect frozen presentation: %q", record.Body)
	}
	path := r.agentResultPath(record.ID)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r.formatAgentResult = func(context.Context, string) (string, error) {
		t.Fatal("retry invoked the formatter")
		return "", nil
	}
	retry, err := r.recordAgentResult(event)
	if err != nil || retry != record || agentResultBody(retry) != record.Body {
		t.Fatalf("retry did not reuse the receipt: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatalf("retry changed receipt bytes: %v", err)
	}
	source, err := os.ReadFile(event.PrivateRef)
	if err != nil || string(source) != string(original) {
		t.Fatalf("source bytes changed: %v", err)
	}

	event.Transition, event.State, event.Reason = "dependency-wait", "dependency_wait", "dependency"
	event.OwnerRequired, event.OwnerQuestion, event.Next = false, AgentOwnerQuestion{}, "wait_dependency"
	if _, err := r.recordAgentResult(event); err != nil {
		t.Fatal(err)
	}
}

func TestAgentResultFormatterFailureLeavesNewReportUnreserved(t *testing.T) {
	r, _ := fixture(t)
	event := resultEvent()
	for _, format := range []func(context.Context, string) (string, error){
		func(context.Context, string) (string, error) { return "", errors.New("private diagnostics") },
		func(_ context.Context, text string) (string, error) { return "<@123>" + text, nil },
		func(_ context.Context, text string) (string, error) { return strings.Repeat("あ", 1700) + text, nil },
	} {
		r.formatAgentResult = format
		if _, err := r.recordAgentResult(event); !errors.Is(err, errAgentResultFormat) {
			t.Fatalf("invalid formatter result was accepted: %v", err)
		}
		if _, err := os.Stat(r.agentResultPath(agentResultID(event))); !os.IsNotExist(err) {
			t.Fatalf("invalid formatter result left a receipt: %v", err)
		}
	}
	r.formatAgentResult = func(_ context.Context, text string) (string, error) { return text, nil }
	if _, err := r.recordAgentResult(event); err != nil {
		t.Fatalf("corrected retry could not save its first receipt: %v", err)
	}
}

func TestAgentResultFormattingDoesNotHoldReceiptLock(t *testing.T) {
	r, _ := fixture(t)
	e := resultEvent()
	var winner AgentResultRecord
	r.formatAgentResult = func(ctx context.Context, _ string) (string, error) {
		other := *r
		other.formatAgentResult = nil
		var err error
		winner, err = other.recordAgentResultWithin(ctx, e)
		if err != nil {
			t.Fatalf("another recorder could not publish while formatting: %v", err)
		}
		return "", errAgentResultFormat
	}
	got, err := r.recordAgentResult(e)
	if err != nil || winner.ID == "" || got != winner {
		t.Fatalf("existing receipt did not win the concurrent formatting attempt: %v", err)
	}
}

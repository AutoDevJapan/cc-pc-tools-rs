package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentResultCLIRecordsInitializationFailureWithoutChildOrCredentials(t *testing.T) {
	r, _ := fixture(t)
	t.Setenv("GODD_DISCORD_BOT_TOKEN", "")
	r.Config.Since = r.State.Since
	r.Config.NotifyConfig = filepath.Join(r.Config.Home, "destination.json")
	config := filepath.Join(r.Config.Home, "config.json")
	if publish(r.Config.NotifyConfig, r.State.Destination) != nil || publish(config, r.Config) != nil || r.save() != nil {
		t.Fatal("fixture")
	}
	e := resultEvent()
	e.Source = "launcher"
	e.Child = ""
	e.Parent = ""
	e.State = "start_failed"
	e.Reason = "initialization_rejected"
	e.PrivateRef = filepath.Join(r.Config.Home, "private-reference.json")
	input := filepath.Join(r.Config.Home, "input.json")
	if publish(input, e) != nil {
		t.Fatal("fixture")
	}
	var out bytes.Buffer
	failFormat := func(context.Context, string) (string, error) { return "", errAgentResultFormat }
	args := []string{"--config", config, "record", "--input", input}
	if code := agentResultCLI(args, &out, failFormat); code != 75 || out.String() != "format_retry_same_input\n" {
		t.Fatalf("formatter failure did not request the same input: %d %s", code, out.String())
	}
	out.Reset()
	format := func(_ context.Context, text string) (string, error) {
		return strings.Replace(text, "担当の結果を親へ返しました", "担当の結果を親へ報告しました", 1), nil
	}
	code := agentResultCLI(args, &out, format)
	var p map[string]any
	if code != 0 || json.Unmarshal(out.Bytes(), &p) != nil || p["delivery"] != "pending" || p["work_completed"] != false || p["parent_received_at"] == "" {
		t.Fatalf("CLI success was confused with work/delivery success: %d %s", code, out.String())
	}
	if strings.Contains(out.String(), e.PrivateRef) {
		t.Fatal("private reference printed")
	}
	if record := r.mustAgentResult(t, agentResultID(e)); !strings.Contains(record.Body, "担当の結果を親へ報告しました") {
		t.Fatal("record command did not freeze the formatted prose")
	}
	out.Reset()
	if agentResultCLI([]string{"--config", config, "status", "--id", p["record_id"].(string)}, &out, nil) != 0 {
		t.Fatal("durable parent receipt cannot be retrieved")
	}
	if !strings.Contains(out.String(), `"delivery":"pending"`) {
		t.Fatal("stored parent result lost")
	}
}

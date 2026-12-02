package main

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const agentResultFormatterPath = "D:/CC/Tools/godd-unslop/godd-unslop.exe"

var errAgentResultFormat = errors.New("agent result formatting deferred")

func runAgentResultFormatter(ctx context.Context, text string) (string, error) {
	// Admission holds receive.lock. Keep the formatter within its short retry window.
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, agentResultFormatterPath, "format", "-")
	hide(cmd)
	cmd.Env = []string{}
	cmd.Stdin = strings.NewReader(text)
	cmd.WaitDelay = 250 * time.Millisecond
	var output limitedBuffer
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil || output.Overflow {
		return "", errAgentResultFormat
	}
	return output.String(), nil
}

func formatAgentResultProse(prose []string, format func(string) (string, error)) ([]string, error) {
	// The formatter sees only generated prose. Assemble the question, notification
	// heading, status fields and record marker from the original data afterwards.
	text, err := format(strings.Join(prose, "\n\n"))
	if err != nil || !utf8.ValidString(text) {
		return nil, errAgentResultFormat
	}
	result := strings.Split(text, "\n\n")
	if len(result) != len(prose) {
		return nil, errAgentResultFormat
	}
	for _, part := range result {
		if strings.TrimSpace(part) == "" || strings.IndexFunc(part, func(r rune) bool {
			return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
		}) >= 0 || strings.Contains(part, "<@") || strings.Contains(part, "@everyone") || strings.Contains(part, "@here") {
			return nil, errAgentResultFormat
		}
	}
	return result, nil
}

func windowsAgentResultFormatter() func(context.Context, string) (string, error) {
	if runtime.GOOS == "windows" {
		return runAgentResultFormatter
	}
	return nil
}

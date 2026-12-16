//go:build windows

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

const (
	dsRunnerCurrentProducerBase  = "ce05531d712ed2c464760f78d93985db58a36d17"
	dsRunnerPreviousProducerBase = "95c1004e0017cb9d8d3b16f93daa72706eaccca1"
)

func TestDSRunnerProducerBaseChecksCurrentHistory(t *testing.T) {
	base := dsRunnerCurrentProducerBase
	descendant := strings.Repeat("a", 40)
	tests := []struct {
		name, producer, relation, reportedBase, mergeBase string
		status                                            int
		want                                              string
		reachesFile                                       bool
	}{
		{"identical", base, "identical", base, base, http.StatusOK, "ds_runner_producer_file_mismatch", true},
		{"ahead", descendant, "ahead", base, base, http.StatusOK, "ds_runner_producer_file_mismatch", true},
		{"behind", descendant, "behind", base, base, http.StatusOK, "ds_runner_producer_compare_mismatch", false},
		{"diverged", descendant, "diverged", base, base, http.StatusOK, "ds_runner_producer_compare_mismatch", false},
		{"previous-base", descendant, "ahead", dsRunnerPreviousProducerBase, base, http.StatusOK, "ds_runner_producer_compare_mismatch", false},
		{"previous-merge-base", descendant, "ahead", base, dsRunnerPreviousProducerBase, http.StatusOK, "ds_runner_producer_compare_mismatch", false},
		{"generation-three-no-common-ancestor", "2afd2669e43d356d997e027ffdeb8a7d63d2b6b2", "", "", "", http.StatusNotFound, "ds_runner_producer_compare_http_404", false},
		{"generation-four-no-common-ancestor", "051b1dd5c1562580f31ce1465f083722dd91a2a3", "", "", "", http.StatusNotFound, "ds_runner_producer_compare_http_404", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pin := dsRunnerFixturePin([]byte("producer comparison fixture"))
			pin.Producer = test.producer
			compareURL := dsRunnerAPI + "/compare/" + base + "..." + pin.Producer
			firstFile := dsRunnerProducerFiles[0]
			fileURL := dsRunnerAPI + "/contents/" + firstFile.Path + "?ref=" + pin.Producer
			var requests []string
			client := &http.Client{Transport: dsRunnerFixtureTransport(func(req *http.Request) (*http.Response, error) {
				url := req.URL.String()
				requests = append(requests, url)
				if !dsRunnerAllowed(req, pin) {
					t.Fatalf("unexpected request %q", url)
				}
				status := http.StatusOK
				var body map[string]any
				switch url {
				case compareURL:
					status = test.status
					body = map[string]any{
						"status":            test.relation,
						"base_commit":       map[string]string{"sha": test.reportedBase},
						"merge_base_commit": map[string]string{"sha": test.mergeBase},
					}
				case fileURL:
					// Matching GitHub metadata still requires the actual blob bytes.
					changed := []byte("different producer content")
					body = map[string]any{
						"type": "file", "sha": firstFile.Blob, "encoding": "base64",
						"content": base64.StdEncoding.EncodeToString(changed), "size": len(changed),
					}
				default:
					t.Fatalf("request went past the first mismatched check: %q", url)
				}
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
			})}
			if got := dsRunnerFailureReason(dsRunnerVerifyProducerSource(context.Background(), client, pin)); got != test.want {
				t.Fatalf("stop reason %q, want %q", got, test.want)
			}
			wantRequests := []string{compareURL}
			if test.reachesFile {
				wantRequests = append(wantRequests, fileURL)
			}
			if !slices.Equal(requests, wantRequests) {
				t.Fatalf("requests %q, want %q", requests, wantRequests)
			}
		})
	}
}

func TestDSRunnerProducerBaseKeepsFixedRequestScope(t *testing.T) {
	pin := dsRunnerFixturePin([]byte("producer request fixture"))
	pin.Producer = dsRunnerCurrentProducerBase
	newComparison := "/compare/" + dsRunnerCurrentProducerBase + "..." + pin.Producer
	accepted, err := http.NewRequest(http.MethodGet, dsRunnerAPI+newComparison, nil)
	if err != nil || !dsRunnerAllowed(accepted, pin) {
		t.Fatalf("fixed comparison request rejected: %v", err)
	}
	for _, target := range []string{
		dsRunnerAPI + "/compare/" + dsRunnerPreviousProducerBase + "..." + pin.Producer,
		"https://api.github.com/repos/another-owner/cc-pc-tools-rs" + newComparison,
		"https://example.invalid/repos/AutoDevJapan/cc-pc-tools-rs" + newComparison,
		dsRunnerAPI + newComparison + "?per_page=100",
	} {
		req, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if dsRunnerAllowed(req, pin) {
			t.Errorf("unexpectedly allowed %q", target)
		}
	}
	for _, retired := range dsRunnerRetiredCaptures {
		req, err := http.NewRequest(http.MethodGet, dsRunnerAPI+"/compare/"+dsRunnerCurrentProducerBase+"..."+retired.Pin.Producer, nil)
		if err != nil {
			t.Fatal(err)
		}
		pin.Producer = retired.Pin.Producer
		if !dsRunnerAllowed(req, pin) {
			t.Fatalf("fixture for generation %d did not reach the retirement check", retired.Generation)
		}
		if dsRunnerAllowed(req, retired.Pin) {
			t.Errorf("generation %d allowed a producer comparison", retired.Generation)
		}
	}
}

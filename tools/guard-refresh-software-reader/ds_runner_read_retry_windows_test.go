//go:build windows

package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDSRunnerMetadataReadRetriesOnlyClosedTransientResponses(t *testing.T) {
	for _, test := range []struct {
		name       string
		first      int
		second     int
		retryAfter string
		closeErr   error
		cancel     bool
		want       string
	}{
		{name: "bad-gateway-then-ok", first: http.StatusBadGateway, second: http.StatusOK},
		{name: "retry-exhausted-reports-last-status", first: http.StatusServiceUnavailable, second: http.StatusGatewayTimeout, want: "ds_runner_run_http_504"},
		{name: "server-requested-backoff", first: http.StatusServiceUnavailable, retryAfter: "60", want: "ds_runner_run_http_503"},
		{name: "rate-limited", first: http.StatusTooManyRequests, want: "ds_runner_run_http_429"},
		{name: "expired", first: http.StatusGone, want: "ds_runner_run_http_410"},
		{name: "close-failed", first: http.StatusBadGateway, closeErr: errors.New("private detail"), want: "ds_runner_run_http_502"},
		{name: "cancelled", first: http.StatusBadGateway, cancel: true, want: dsRunnerFailureCancelled},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			endpoint := dsRunnerAPI + "/actions/runs/17"
			var bodies []*dsRunnerFixtureBody
			client := &http.Client{Transport: dsRunnerFixtureTransport(func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodGet || req.URL.String() != endpoint {
					t.Fatal("retry changed the request")
				}
				status := test.first
				header := make(http.Header)
				body := &dsRunnerFixtureBody{Reader: bytes.NewReader([]byte("unavailable")), closeErr: test.closeErr}
				switch len(bodies) {
				case 0:
					if test.retryAfter != "" {
						header.Set("Retry-After", test.retryAfter)
					}
					if test.cancel {
						cancel()
					}
				case 1:
					if test.second == 0 || bodies[0].closed != 1 {
						t.Fatal("retried before a safe response close")
					}
					status = test.second
					body = &dsRunnerFixtureBody{Reader: bytes.NewReader([]byte("{}"))}
				default:
					t.Fatal("retried more than once")
				}
				bodies = append(bodies, body)
				return &http.Response{StatusCode: status, Header: header, Body: body}, nil
			})}
			raw, err := dsRunnerHTTPBytes(ctx, client, endpoint, 1024)
			if dsRunnerFailureReason(err) != test.want || (err == nil) != (test.want == "") {
				t.Fatalf("read returned %q and %v, want reason %q", raw, err, test.want)
			}
			wantCalls := 1
			if test.second != 0 {
				wantCalls = 2
			}
			if len(bodies) != wantCalls {
				t.Fatalf("made %d requests, want %d", len(bodies), wantCalls)
			}
			for _, body := range bodies {
				if body.closed != 1 {
					t.Fatalf("closed response %d times", body.closed)
				}
			}
			if (err == nil && string(raw) != "{}") || (err != nil && raw != nil) {
				t.Fatal("unexpected response body")
			}
			if dsRunnerCleanupFact(err) != (test.closeErr != nil) {
				t.Fatal("cleanup result changed")
			}
		})
	}
}

func TestDSRunnerRedirectedReadRestartsAtFixedEndpoint(t *testing.T) {
	const endpoint = dsRunnerAPI + "/actions/artifacts/17/zip"
	const destination = "https://fixture.actions.githubusercontent.com/archive-"
	for _, test := range []struct {
		name       string
		status     int
		retryAfter string
		wantReason string
		wantReads  int
	}{
		{name: "refresh-redirect-after-bad-gateway", status: http.StatusBadGateway, wantReads: 2},
		{name: "honor-backoff", status: http.StatusServiceUnavailable, retryAfter: "30", wantReason: "ds_runner_artifact_object_http_503", wantReads: 1},
		{name: "expired-object", status: http.StatusGone, wantReason: "ds_runner_artifact_object_http_410", wantReads: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			var redirectBodies, objectBodies []*dsRunnerFixtureBody
			api := &http.Client{Transport: dsRunnerFixtureTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != endpoint || req.Method != http.MethodGet {
					t.Fatal("download changed the GitHub request")
				}
				if len(objectBodies) > 0 && objectBodies[len(objectBodies)-1].closed != 1 {
					t.Fatal("download restarted with a response body still open")
				}
				body := &dsRunnerFixtureBody{Reader: bytes.NewReader(nil)}
				redirectBodies = append(redirectBodies, body)
				header := make(http.Header)
				header.Set("Location", destination+strconv.Itoa(len(redirectBodies)))
				return &http.Response{StatusCode: http.StatusFound, Header: header, Body: body}, nil
			})}
			object := &http.Client{Transport: dsRunnerFixtureTransport(func(req *http.Request) (*http.Response, error) {
				attempt := len(objectBodies) + 1
				if attempt != len(redirectBodies) || req.URL.String() != destination+strconv.Itoa(attempt) ||
					req.Method != http.MethodGet || req.Header.Get("Authorization") != "" {
					t.Fatal("download did not use a fresh credential-free redirect")
				}
				status := http.StatusOK
				header := make(http.Header)
				data := []byte("archive")
				if attempt == 1 {
					status = test.status
					data = nil
					if test.retryAfter != "" {
						header.Set("Retry-After", test.retryAfter)
					}
				}
				body := &dsRunnerFixtureBody{Reader: bytes.NewReader(data)}
				objectBodies = append(objectBodies, body)
				return &http.Response{StatusCode: status, Header: header, Body: body}, nil
			})}

			raw, err := dsRunnerReadRedirected(context.Background(), api, object, endpoint, 1024)
			if dsRunnerFailureReason(err) != test.wantReason || (err == nil) != (test.wantReason == "") {
				t.Fatalf("download returned %q and %v, want reason %q", raw, err, test.wantReason)
			}
			if len(redirectBodies) != test.wantReads || len(objectBodies) != test.wantReads {
				t.Fatalf("made %d GitHub and %d object requests, want %d each", len(redirectBodies), len(objectBodies), test.wantReads)
			}
			for i, body := range redirectBodies {
				if body.closed != 1 || objectBodies[i].closed != 1 {
					t.Fatal("download left the response open")
				}
			}
			if (err == nil && string(raw) != "archive") || (err != nil && raw != nil) {
				t.Fatal("unexpected download bytes")
			}
		})
	}
}

func TestDSRunnerReadRetainsNestedResponseCleanup(t *testing.T) {
	for _, mode := range []string{"metadata", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: dsRunnerFixtureTransport(func(*http.Request) (*http.Response, error) {
				calls++
				return nil, errors.Join(errGHAGuardResponseCleanup, errors.New("private transport detail"))
			})}

			ctx := context.Background()
			var raw []byte
			var err error
			want := "ds_runner_repository_unavailable"
			if mode == "metadata" {
				raw, err = dsRunnerHTTPBytes(ctx, client, dsRunnerAPI, 1024)
			} else {
				want = "ds_runner_artifact_unavailable"
				raw, err = dsRunnerReadRedirected(ctx, client, client, dsRunnerAPI+"/actions/artifacts/17/zip", 1024)
			}
			if calls != 1 || raw != nil || !dsRunnerCleanupFact(err) || dsRunnerFailureReason(err) != want {
				t.Fatalf("read attempts = %d, raw = %q, error = %v, want %s and a cleanup failure", calls, raw, err, want)
			}
			if strings.Contains(err.Error(), "private") {
				t.Fatal("transport details escaped")
			}
		})
	}
}

func TestDSRunnerReadRetainsCleanupOnInvalidRedirect(t *testing.T) {
	for _, mode := range []string{"metadata", "artifact-api", "artifact-object"} {
		t.Run(mode, func(t *testing.T) {
			body := &dsRunnerFixtureBody{Reader: bytes.NewReader(nil), closeErr: errors.New("private close error")}
			badRedirect := &http.Client{Transport: dsRunnerFixtureTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"https://example.invalid/%zz"}}, Body: body}, nil
			})}
			validRedirect := &http.Client{Transport: dsRunnerFixtureTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": {"https://fixture.actions.githubusercontent.com/fixed-archive"}},
					Body:       http.NoBody,
				}, nil
			})}
			ctx := context.Background()
			archiveURL := dsRunnerAPI + "/actions/artifacts/17/zip"
			want := "ds_runner_artifact_unavailable"
			var raw []byte
			var err error
			switch mode {
			case "metadata":
				want = "ds_runner_repository_unavailable"
				raw, err = dsRunnerHTTPBytes(ctx, badRedirect, dsRunnerAPI, 1024)
			case "artifact-api":
				raw, err = dsRunnerReadRedirected(ctx, badRedirect, validRedirect, archiveURL, 1024)
			case "artifact-object":
				want = "ds_runner_artifact_object_unavailable"
				raw, err = dsRunnerReadRedirected(ctx, validRedirect, badRedirect, archiveURL, 1024)
			}
			if raw != nil || body.closed != 1 || !dsRunnerCleanupFact(err) || dsRunnerFailureReason(err) != want {
				t.Fatalf("got bytes=%d closes=%d error=%v, want %s and a cleanup failure", len(raw), body.closed, err, want)
			}
			if strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "example.invalid") {
				t.Fatal("transport details escaped")
			}
		})
	}
}

func TestDSRunnerTrustRootKeepsRequestCleanupFailure(t *testing.T) {
	var bodies []*dsRunnerFixtureBody
	client := &http.Client{Transport: dsRunnerFixtureTransport(func(*http.Request) (*http.Response, error) {
		body := &dsRunnerFixtureBody{Reader: bytes.NewReader(nil), closeErr: errors.New("private detail")}
		bodies = append(bodies, body)
		return &http.Response{StatusCode: http.StatusNotFound, Body: body}, nil
	})}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	trusted, err := dsRunnerFetchTrustedRoot(ctx, client)
	if len(bodies) == 0 || trusted != nil || dsRunnerFailureReason(err) != "ds_runner_trust_root_unavailable" || !dsRunnerCleanupFact(err) {
		t.Fatalf("requests=%d trusted=%t error=%v, want a trust-root cleanup failure", len(bodies), trusted != nil, err)
	}
	for _, body := range bodies {
		if body.closed != 1 {
			t.Fatalf("closed a TUF response %d times", body.closed)
		}
	}
	if strings.Contains(err.Error(), "private") {
		t.Fatal("transport details escaped")
	}
}

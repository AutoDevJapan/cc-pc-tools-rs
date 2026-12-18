//go:build windows && ds_runner_h1_acceptance

package main

import (
    "bytes"
    "context"
    "encoding/base64"
    "encoding/json"
    "io"
    "net/http"
    "os"
    "strconv"
    "testing"
    "time"
)

// A reviewed successor pins the expiry and observed byte lengths here in
// the same change as the runtime capture tuple. Zero values are unavailable.
type dsRunnerH1CaptureEvidence struct {
	runID, artifactID int64
	producer string
	expiresAt string
	archiveBytes, payloadBytes, captureBytes, proofBytes, bundleBytes int
}

var dsRunnerH1Expected = dsRunnerH1CaptureEvidence{
	runID:        49784971177,
	artifactID:   16992713510,
	producer:     "7f737b66b401f49658bee2793703d258c683d175",
	expiresAt:    "2026-12-23T11:23:40Z",
	archiveBytes: 14472201,
	payloadBytes: 14213632,
	captureBytes: 1012,
	proofBytes:   257159,
	bundleBytes:  11432,
}

func (e dsRunnerH1CaptureEvidence) failure(pin dsRunnerCapturePin, now time.Time) string {
	if !dsRunnerPinValid(pin) {
		return "capture_not_bound"
	}
	expiry, err := time.Parse(time.RFC3339, e.expiresAt)
	if err != nil || expiry.Sub(now) < 10*time.Minute {
		return "retention_window"
	}
	if e.runID != pin.RunID || e.artifactID != pin.ArtifactID || e.producer != pin.Producer ||
		e.archiveBytes <= 0 || e.archiveBytes > 64<<20 ||
		e.payloadBytes <= 0 || e.payloadBytes > 32<<20 ||
		e.captureBytes <= 0 || e.captureBytes > 64<<10 ||
		e.proofBytes <= 0 || e.proofBytes > 8<<20 ||
		e.bundleBytes <= 0 || e.bundleBytes > 4<<20 {
		return "capture_evidence_mismatch"
	}
	return ""
}

// The tagged acceptance is an explicit real-material test. Missing inputs fail;
// ordinary unit runs do not silently turn an unexecuted real test into a pass.
func dsRunnerH1Material(t *testing.T, name, path string, size int, expected string) []byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("actual H1 input unavailable: %s", name)
	}
	raw, readErr := io.ReadAll(io.LimitReader(f, int64(size)+1))
	closeErr := f.Close()
	if readErr != nil || closeErr != nil {
		clear(raw)
		t.Fatalf("actual H1 input read failed: %s", name)
	}
	if len(raw) != size || digest(raw) != expected {
		clear(raw)
		t.Fatalf("actual H1 input differs from the fixed capture: %s", name)
	}
	t.Cleanup(func() { clear(raw) })
	return raw
}
func TestDSRunnerH1ActualBytesAndSigstore(t *testing.T){
    p:=dsRunnerAdmittedCapture
    expected := dsRunnerH1Expected
    if reason := expected.failure(p, time.Now().UTC()); reason != "" {
        t.Logf("DS_RUNNER_H1_NOT_EXECUTED=%s", reason)
        t.FailNow()
    }
    archive,signed:=dsRunnerH1ActualMaterials(t,p,expected)
    ctx,cancel:=context.WithTimeout(context.Background(),2*time.Minute);defer cancel()
    held,err:=dsRunnerReadArchive(ctx,archive,p);if err!=nil{t.Fatalf("actual ZIP/proof/PE not accepted: %v",err)};defer held.erase()
    if len(archive)!=expected.archiveBytes||len(signed)!=expected.bundleBytes||len(held.payload)!=expected.payloadBytes||len(held.capture)!=expected.captureBytes||len(held.proof)!=expected.proofBytes{t.Fatal("actual H1 file lengths changed")}
    transport:=&http.Transport{Proxy:nil,TLSHandshakeTimeout:10*time.Second,ResponseHeaderTimeout:15*time.Second};defer transport.CloseIdleConnections();client:=&http.Client{Transport:transport,Timeout:30*time.Second}
    trusted,err:=dsRunnerFetchTrustedRoot(ctx,client);if err!=nil{t.Fatalf("actual TUF trust material: %v",err)}
    if err=dsRunnerVerifySignedSubjects(ctx,trusted,signed,p);err!=nil{t.Fatalf("actual signature/identity/SCT/tlog/subjects: %v",err)}
	runControl := func(name string, check func(*testing.T)) {
		t.Helper()
		if err := ctx.Err(); err != nil {
			t.Fatalf("H1 context ended before %s: %v", name, err)
		}
		t.Run(name, check)
		if err := ctx.Err(); err != nil {
			t.Fatalf("H1 context ended during %s: %v", name, err)
		}
	}
    runControl("proof-compiler-exit",func(t *testing.T){var proof dsRunnerSourceProof;if json.Unmarshal(held.proof,&proof)!=nil{t.Fatal("proof decode")};one:=1;proof.CompilerExit=&one;changed,err:=json.Marshal(proof);if err!=nil||bytes.Equal(changed,held.proof){t.Fatal("proof mutation not made")};m:=held.manifest;m.SourceManifestSHA=digest(changed);if dsRunnerProofMatches(ctx,changed,m)==nil{t.Fatal("nonzero compiler exit accepted after the outer digest was matched")}})
    runControl("proof-after-differs",func(t *testing.T){var proof dsRunnerSourceProof;if json.Unmarshal(held.proof,&proof)!=nil{t.Fatal("proof decode")};var after dsRunnerBefore;if json.Unmarshal(proof.After,&after)!=nil{t.Fatal("after decode")};after.RunID++;proof.After,_=json.Marshal(after);changed,err:=json.Marshal(proof);if err!=nil||bytes.Equal(changed,held.proof){t.Fatal("after mutation not made")};m:=held.manifest;m.SourceManifestSHA=digest(changed);if dsRunnerProofMatches(ctx,changed,m)==nil{t.Fatal("changed after snapshot accepted with a matched outer digest")}})
    runControl("payload-subject-mismatch",func(t *testing.T){changed:=append([]byte(nil),held.payload...);defer clear(changed);changed[len(changed)-1]^=1;wrong:=p;wrong.OutputSHA=digest(changed);if wrong.OutputSHA==p.OutputSHA{t.Fatal("payload mutation was vacuous")};if dsRunnerVerifySignedSubjects(ctx,trusted,signed,wrong)==nil{t.Fatal("real signature accepted another payload digest")}})
    runControl("signature-byte-mutated",func(t *testing.T){var material map[string]json.RawMessage;if json.Unmarshal(signed,&material)!=nil{t.Fatal("bundle decode")};var envelope struct{Payload string `json:"payload"`;PayloadType string `json:"payloadType"`;Signatures []struct{Sig string `json:"sig"`;KeyID string `json:"keyid,omitempty"`} `json:"signatures"`};if json.Unmarshal(material["dsseEnvelope"],&envelope)!=nil||len(envelope.Signatures)!=1{t.Fatal("actual signature count")};signature,err:=base64.StdEncoding.DecodeString(envelope.Signatures[0].Sig);if err!=nil||len(signature)==0{t.Fatal("signature decode")};signature[len(signature)-1]^=1;envelope.Signatures[0].Sig=base64.StdEncoding.EncodeToString(signature);material["dsseEnvelope"],_=json.Marshal(envelope);changed,err:=json.Marshal(material);if err!=nil||bytes.Equal(changed,signed){t.Fatal("signature mutation not made")};wrong:=p;wrong.BundleSHA=digest(changed);if dsRunnerVerifySignedSubjects(ctx,trusted,changed,wrong)==nil{t.Fatal("signature mutation accepted after the bundle hash was matched")}})
    runControl("nil-root",func(t *testing.T){if dsRunnerVerifySignedSubjects(ctx,nil,signed,p)==nil{t.Fatal("actual bundle accepted with no trust material")}})
    runControl("cancelled",func(t *testing.T){stopped,stop:=context.WithCancel(ctx);stop();if dsRunnerVerifySignedSubjects(stopped,trusted,signed,p)==nil{t.Fatal("cancelled verification accepted the unchanged real bundle")}})
    runControl("wrong-producer",func(t *testing.T){wrong:=p;wrong.Producer="0000000000000000000000000000000000000001";if dsRunnerVerifySignedSubjects(ctx,trusted,signed,wrong)==nil{t.Fatal("actual signature accepted another producer identity")}})
	if err := ctx.Err(); err != nil {
		t.Fatalf("H1 context ended before completion: %v", err)
	}
    if !t.Failed() {t.Logf("DS_RUNNER_H1_ACTUAL=payload_proof_signature_root_SCT_tlog_verified; runtime_candidate=not_issued; installed=not_tested; run=%d; artifact=%d; producer=%s",p.RunID,p.ArtifactID,p.Producer)}
}

// Hosted acquisition is fixture data only. It does not call the normal
// constructor, verify the owner credential, or issue a runtime candidate.
// The archive and the attestation list are both read with the job token, because
// an unauthenticated API request was refused (HTTP 403) in a hosted job of this
// repository, which says nothing about the captured bytes.
func dsRunnerH1ActualMaterials(t *testing.T,p dsRunnerCapturePin,expected dsRunnerH1CaptureEvidence)([]byte,[]byte){
    t.Helper()
	zipPath, zipSet := os.LookupEnv("DS_RUNNER_H1_ZIP")
	bundlePath, bundleSet := os.LookupEnv("DS_RUNNER_H1_BUNDLE")
	if zipSet || bundleSet {
		if zipPath == "" || bundlePath == "" {
			t.Fatal("set both DS_RUNNER_H1_ZIP and DS_RUNNER_H1_BUNDLE to the fixed capture files")
		}
		return dsRunnerH1Material(t, "DS_RUNNER_H1_ZIP", zipPath, expected.archiveBytes, p.ArchiveSHA),
			dsRunnerH1Material(t, "DS_RUNNER_H1_BUNDLE", bundlePath, expected.bundleBytes, p.BundleSHA)
	}
    if os.Getenv("GITHUB_ACTIONS")!="true"||os.Getenv("GITHUB_REPOSITORY")!="AutoDevJapan/cc-pc-tools-rs"||os.Getenv("GITHUB_SERVER_URL")!="https://github.com"||os.Getenv("GH_TOKEN")==""{t.Fatal("actual H1 inputs missing; hosted fixture acquisition is not available")}
    ctx,cancel:=context.WithTimeout(context.Background(),2*time.Minute);defer cancel();owned,stop:=context.WithCancel(context.Background())
    apiTransport:=&http.Transport{Proxy:nil,TLSHandshakeTimeout:10*time.Second,ResponseHeaderTimeout:15*time.Second};objectTransport:=&http.Transport{Proxy:nil,TLSHandshakeTimeout:10*time.Second,ResponseHeaderTimeout:15*time.Second}
    defer apiTransport.CloseIdleConnections();defer objectTransport.CloseIdleConnections()
    session:=&dsRunnerCredential{secret:[]byte(os.Getenv("GH_TOKEN")),base:apiTransport,pin:p,root:owned,cancel:stop,ready:true,done:make(chan struct{})}
    defer func(){cleanup,c:=context.WithTimeout(context.Background(),5*time.Second);defer c();if err:=session.Close(cleanup);err!=nil{t.Error("hosted fixture credential cleanup failed")}}()
    api:=&http.Client{Transport:session,Timeout:30*time.Second,CheckRedirect:func(*http.Request,[]*http.Request)error{return http.ErrUseLastResponse}};object:=&http.Client{Transport:objectTransport,Timeout:30*time.Second}
	archive, err := dsRunnerReadRedirected(ctx, api, object, dsRunnerAPI+"/actions/artifacts/"+strconv.FormatInt(p.ArtifactID, 10)+"/zip", int64(expected.archiveBytes))
	if err != nil {
		t.Fatalf("actual H1 archive acquisition failed: %s (cleanup_failed=%t)", dsRunnerFailureReason(err), dsRunnerCleanupFact(err))
	}
	if len(archive) != expected.archiveBytes || digest(archive) != p.ArchiveSHA {
		clear(archive)
		t.Fatal("actual H1 archive differs from the fixed capture")
	}
	t.Cleanup(func() { clear(archive) })
	document, err := dsRunnerHTTPBytes(ctx, api, dsRunnerAPI+"/attestations/sha256:"+p.OutputSHA+"?per_page=100", 8<<20)
	if err != nil {
		t.Fatalf("actual H1 attestation acquisition failed: %s (cleanup_failed=%t)", dsRunnerFailureReason(err), dsRunnerCleanupFact(err))
	}
	defer clear(document)
    signed,err:=ghaFreshBundleFromJSON(document,ghaGuardPublicationRecord{OutputSHA:p.OutputSHA,AttestationID:p.AttestationID});if err!=nil||len(signed)!=expected.bundleBytes||digest(signed)!=p.BundleSHA{clear(signed);t.Fatal("actual public H1 bundle bytes changed")};t.Cleanup(func(){clear(signed)});return archive,signed
}

func TestDSRunnerH1RequiresBoundCaptureEvidence(t *testing.T) {
	pin := dsRunnerFixturePin([]byte("review fixture"))
	now := time.Date(2026, 12, 16, 19, 0, 0, 0, time.UTC)
	expected := dsRunnerH1CaptureEvidence{
		runID: pin.RunID, artifactID: pin.ArtifactID, producer: pin.Producer,
		expiresAt: now.Add(10*time.Minute).Format(time.RFC3339),
		archiveBytes: 10, payloadBytes: 6, captureBytes: 2, proofBytes: 3, bundleBytes: 4,
	}
	for _, tt := range []struct {
		name string
		edit func(*dsRunnerH1CaptureEvidence)
		want string
	}{
		{name: "exactly-ten-minutes"},
		{name: "another-run", edit: func(e *dsRunnerH1CaptureEvidence) { e.runID++ }, want: "capture_evidence_mismatch"},
		{name: "another-artifact", edit: func(e *dsRunnerH1CaptureEvidence) { e.artifactID++ }, want: "capture_evidence_mismatch"},
		{name: "another-producer", edit: func(e *dsRunnerH1CaptureEvidence) { e.producer = "" }, want: "capture_evidence_mismatch"},
		{name: "retention-too-short", edit: func(e *dsRunnerH1CaptureEvidence) {
			e.expiresAt = now.Add(10*time.Minute - time.Second).Format(time.RFC3339)
		}, want: "retention_window"},
		{name: "expired", edit: func(e *dsRunnerH1CaptureEvidence) {
			e.expiresAt = now.Format(time.RFC3339)
		}, want: "retention_window"},
		{name: "missing-expiry", edit: func(e *dsRunnerH1CaptureEvidence) { e.expiresAt = "" }, want: "retention_window"},
		{name: "missing-length", edit: func(e *dsRunnerH1CaptureEvidence) { e.bundleBytes = 0 }, want: "capture_evidence_mismatch"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			observed := expected
			if tt.edit != nil {
				tt.edit(&observed)
			}
			if got := observed.failure(pin, now); got != tt.want {
				t.Fatalf("fixed observation failure = %q, want %q", got, tt.want)
			}
		})
	}
}

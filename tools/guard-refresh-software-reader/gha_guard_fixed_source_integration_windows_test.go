//go:build windows

package main

import (
    "archive/zip"
    "bytes"
    "context"
    "encoding/json"
    "fmt"
    "net/http"
    "strings"
    "sync/atomic"
    "testing"
    "time"
)

// Wire format for the retained source audit input.
type ghaGuardFixedSourceFixture struct {
    Repository struct { ID int64 `json:"id"`; FullName string `json:"fullName"` } `json:"repository"`
    Source string `json:"sourceCommit"`
    Tree string `json:"sourceTree"`
    RepoResponse json.RawMessage `json:"repoResponse"`
    CommitResponse json.RawMessage `json:"commitResponse"`
    Trees map[string]json.RawMessage `json:"trees"`
    Blobs map[string][]byte `json:"blobs"`
    Inputs []struct { Path string `json:"path"`; Size int64 `json:"size"`; SHA string `json:"sha256"`; Blob string `json:"gitBlob"` } `json:"inputs"`
}

// Keep the constructor and its archive/input-count validation in regular tests.
// The Git tree is generated in memory and the signature callback is synthetic.
func TestGHAGuardFixedSourceConstructor249(t *testing.T) {
    const inputCount = 249
    fixture := ghaGuardTreeTestFixtureFor(t, "", inputCount)
    records := fixture.records
    manifest:=ghaGuardTestManifest()
    var sourceProof ghaGuardSourceProof
    if json.Unmarshal(ghaGuardTestProof(manifest),&sourceProof)!=nil {t.Fatal("invalid synthetic proof")}
    var snapshot ghaGuardProofSnapshot
    if json.Unmarshal(sourceProof.Before,&snapshot)!=nil {t.Fatal("invalid synthetic snapshot")}
    snapshot.Inputs=records
    inventory,err:=json.Marshal(records);if err!=nil {t.Fatal(err)}
    snapshot.InventorySHA=digest(inventory)
    before,err:=json.Marshal(snapshot);if err!=nil {t.Fatal(err)}
    exit:=0
    proof,err:=json.Marshal(ghaGuardSourceProof{Domain:"guard-gha-source-proof-v1",Before:before,After:before,CompilerExit:&exit});if err!=nil {t.Fatal(err)}
    for _,fault:=range []string{"none","blob-mutated","blob-missing"} {
        t.Run(fault,func(t *testing.T){
            candidateManifest:=manifest
            candidateManifest.SourceManifestSHA=digest(proof)
            capture,err:=json.Marshal(candidateManifest);if err!=nil {t.Fatal(err)}
            var zipped bytes.Buffer;writer:=zip.NewWriter(&zipped)
            for _,item:=range []struct{name string;data []byte}{{"capture.json",capture},{"guard.exe",ghaGuardTestPE()},{"source-proof.json",proof}} {
                out,err:=writer.Create(item.name);if err!=nil {t.Fatal(err)}
                if _,err=out.Write(item.data);err!=nil {t.Fatal(err)}
            }
            if err=writer.Close();err!=nil {t.Fatal(err)}
            archive:=zipped.Bytes()
            e:=ghaGuardMetadataExpectation{RepositoryID:1406818713,HeadRepositoryID:1406818713,Source:candidateManifest.Source,SourceTree:candidateManifest.SourceTree,ProducerRevision:candidateManifest.ProducerRevision,WorkflowPath:".github/workflows/unattended-readiness.yml",Event:"workflow_dispatch",Ref:"refs/heads/main",WorkflowID:7,RunID:candidateManifest.RunID,RunAttempt:candidateManifest.RunAttempt,JobID:candidateManifest.JobID,CheckRunID:candidateManifest.CheckRunID,JobName:"Guard bootstrap artifact",ArtifactID:4,ArtifactName:fmt.Sprintf("guard-bootstrap-%d-%d-%d",candidateManifest.RunID,candidateManifest.RunAttempt,candidateManifest.JobID)}
            publication:=ghaGuardPublicationRecord{Domain:"guard-gha-publication-v1",RepositoryID:e.RepositoryID,Source:e.Source,SourceTree:e.SourceTree,ProducerRevision:e.ProducerRevision,RunID:e.RunID,RunAttempt:e.RunAttempt,JobID:e.JobID,CheckRunID:e.CheckRunID,ArtifactID:e.ArtifactID,ArtifactName:e.ArtifactName,ArchiveSHA:digest(archive),OutputSHA:candidateManifest.OutputSHA,CaptureSHA:digest(capture),SourceManifestSHA:candidateManifest.SourceManifestSHA,AttestationID:"fixture"}
            published,err:=json.Marshal(publication);if err!=nil {t.Fatal(err)}
            material:=&ghaGuardAcquiredEvidence{
                run:ghaGuardRun{RepositoryID:e.RepositoryID,HeadRepositoryID:e.HeadRepositoryID,HeadSHA:e.ProducerRevision,WorkflowPath:e.WorkflowPath,Event:e.Event,HeadBranch:"main",WorkflowID:e.WorkflowID,RunID:e.RunID,RunAttempt:e.RunAttempt,Status:"completed",Conclusion:"success"},
                job:ghaGuardJob{RunID:e.RunID,JobID:e.JobID,CheckRunID:e.CheckRunID,RunAttempt:e.RunAttempt,Name:e.JobName,Status:"completed",Conclusion:"success",UploadStepCompleted:true},
                artifact:ghaGuardArtifact{RepositoryID:e.RepositoryID,HeadRepositoryID:e.HeadRepositoryID,HeadSHA:e.ProducerRevision,RunID:e.RunID,ID:e.ArtifactID,Name:e.ArtifactName,Size:int64(len(archive)),Digest:"sha256:"+publication.ArchiveSHA,ExpiresAt:time.Now().UTC().Add(time.Hour)},
                workflowID:e.WorkflowID,workflowPath:e.WorkflowPath,workflowActive:true,jobLog:append([]byte("2026-01-02T03:04:05.000Z guard_gha_publication_v1="),published...),manifest:candidateManifest,archive:append([]byte(nil),archive...),bundle:[]byte("synthetic-signature"),
            }
            target := "/git/blobs/" + records[0].Blob
            original := fixture.endpoints[target]
            defer func() { fixture.endpoints[target] = original }()
            switch fault {
            case "blob-missing":
                delete(fixture.endpoints, target)
            case "blob-mutated":
                changed := append([]byte(nil), original...)
                changed[0] ^= 1
                fixture.endpoints[target] = changed
            }

            fixture.blobRequests.Store(0)
            var targetCalls atomic.Int64
            client := &http.Client{Transport: ghaGuardTreeTestTransport(func(req *http.Request) (*http.Response, error) {
                if strings.HasSuffix(req.URL.Path, target) {
                    targetCalls.Add(1)
                }
                return fixture.client.Transport.RoundTrip(req)
            })}
            sourceCalls,signatureCalls:=0,0
            sourceCheck:=func(ctx context.Context,held []byte,m ghaGuardManifest)error {
                sourceCalls++
                if len(held)==0||len(material.archive)==0||&held[0]!=&material.archive[0] {return errGHAGuardUnqualified}
                inputs, err := ghaGuardArchiveSourceRecords(ctx, held, m, client)
                if err != nil {
                    return err
                }
                return ghaGuardVerifyGitSnapshot(ctx, client, fixture.commit, fixture.tree, inputs)
            }
            signatureCheck:=func(ctx context.Context,bundle,payload []byte,m ghaGuardManifest)error {
                signatureCalls++
                if sourceCalls!=1||fixture.blobRequests.Load()!=inputCount||!bytes.Equal(payload,ghaGuardTestPE())||m!=candidateManifest {return errGHAGuardUnqualified}
                return nil
            }
            candidate,err:=ghaGuardConstructVerifiedCandidateWith(context.Background(),e,material,signatureCheck,sourceCheck)
            if fault!="none" {if err==nil||candidate!=nil||sourceCalls!=1||signatureCalls!=0||targetCalls.Load()==0 {t.Fatal("source failure did not reach the intended blob boundary",err)};return}
            if err!=nil||candidate==nil||sourceCalls!=1||signatureCalls!=1||fixture.blobRequests.Load()!=inputCount||!candidate.VerifySourceGeneration(){t.Fatal("synthetic 249 source integration failed",err,fixture.blobRequests.Load())}
            owner,err:=candidate.Claim();if err!=nil||owner==nil {t.Fatal("candidate claim failed",err)}
            if err=owner.Close();err!=nil {t.Fatal(err)}
            if err=owner.WaitClosed(context.Background());err!=nil {t.Fatal(err)}
        })
    }
}

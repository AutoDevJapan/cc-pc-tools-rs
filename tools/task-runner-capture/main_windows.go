package main

import (
    "archive/tar"
    "bytes"
    "context"
    "crypto/sha1"
    "crypto/sha256"
    "encoding/binary"
    "encoding/hex"
    "encoding/json"
    "debug/buildinfo"
    "errors"
    "fmt"
    "io"
    "io/fs"
    "debug/pe"
    "net/http"
    "os"
    "os/exec"
    "os/signal"
    "path"
    "path/filepath"
    "reflect"
    "sort"
    "strconv"
    "strings"
    "time"
)

const repositoryID = "1406818713"
const jobKey = "task-runner-capture"
const runnerSource = "ce05531d712ed2c464760f78d93985db58a36d17"
const runnerTree = "34a2c6550c2f9a0ee0b6ee42182d6bbd507a6f4e"
const runnerModuleTree = "d0d012463d11faec2b57efffc80e8c13366dd3fd"
const sourceLimit = 8 << 20
const totalLimit = 64 << 20

var errCapture = errors.New("task_runner_capture_unavailable")

type captureFailureCode uint8

const (
	captureFailureUnknown captureFailureCode = iota
	captureFailureEnvironment
	captureFailureJobBefore
	captureFailureCheckout
	captureFailureAncestry
	captureFailureInputs
	captureFailureGraph
	captureFailureToolchain
	captureFailurePrepare
	captureFailureCompile
	captureFailureBinary
	captureFailureAfter
	captureFailureExport
	captureFailureJobAfter
	captureFailureEvidence
	captureFailureOutput
)

var captureFailureLabels = [...]string{
	captureFailureUnknown:     "unknown",
	captureFailureEnvironment: "environment",
	captureFailureJobBefore:   "job_before",
	captureFailureCheckout:    "source_checkout",
	captureFailureAncestry:    "source_ancestry",
	captureFailureInputs:      "source_inputs",
	captureFailureGraph:       "build_graph",
	captureFailureToolchain:   "toolchain_observation",
	captureFailurePrepare:     "build_prepare",
	captureFailureCompile:     "compile",
	captureFailureBinary:      "compiled_binary",
	captureFailureAfter:       "source_after",
	captureFailureExport:      "output_export",
	captureFailureJobAfter:    "job_after",
	captureFailureEvidence:    "evidence_write",
	captureFailureOutput:      "workflow_output",
}

func (code captureFailureCode) Error() string {
	if int(code) >= len(captureFailureLabels) {
		return captureFailureLabels[captureFailureUnknown]
	}
	return captureFailureLabels[code]
}

// Write only a fixed failure label to the Actions log. Underlying errors can
// contain paths, environment values, HTTP responses or tool output.
func reportCaptureFailure(out io.Writer, err error) int {
	code, _ := err.(captureFailureCode)
	_, _ = io.WriteString(out, "task_runner_capture_failed="+code.Error()+"\n")
	return 1
}

type captureEnv struct {
    workspace, runnerRoot, workflowSource, event string
    runID int64
    checkRunID int64
    attempt int
}

type sourceRecord struct {
    Path string `json:"path"`
    Size int64 `json:"size"`
    SHA string `json:"sha256"`
    Blob string `json:"git_blob"`
}

type runnerObservation struct {OS string `json:"os"`;Version string `json:"version"`;RunnerOS string `json:"runner_os"`;RunnerArch string `json:"runner_arch"`}

type captureCommand struct {
    Directory string `json:"directory"`
    Executable string `json:"executable"`
    Arguments []string `json:"arguments"`
}

type captureBefore struct {
    Domain string `json:"domain"`
    RepositoryID int64 `json:"repository_id"`
    Source string `json:"source"`
    RunID int64 `json:"run_id"`
    RunAttempt int `json:"run_attempt"`
    Event string `json:"event"`
    SourceTree string `json:"source_tree"`
    ModuleTree string `json:"module_tree"`
    ProducerRevision string `json:"producer_revision"`
    CheckRunID int64 `json:"check_run_id"`
    InventorySHA string `json:"inventory_sha256"`
    RunnerToolchainObservationSHA string `json:"runner_toolchain_observation_sha256"`
    RunnerToolchainObservation json.RawMessage `json:"runner_toolchain_observation"`
    BuildGraph json.RawMessage `json:"build_graph"`
    SourceTreeBefore string `json:"source_tree_before"`
    GitTreeSHA string `json:"git_tree_sha256"`
    GitArchiveSHA string `json:"git_archive_sha256"`
    CompileCommand captureCommand `json:"compile_command"`
    RunnerImageSHA string `json:"runner_image_sha256"`
    RunnerImage runnerObservation `json:"runner_image"`
    BuildGraphSHA string `json:"build_graph_sha256"`
    CompileCommandSHA string `json:"compile_command_sha256"`
    Inputs []sourceRecord `json:"inputs"`
}

func lowerHex(s string,n int) bool {
    if len(s)!=n {return false}
    for _,r:=range s {if !((r>='0'&&r<='9')||(r>='a'&&r<='f')) {return false}}
    return true
}
func hashBytes(raw []byte) string {h:=sha256.Sum256(raw);return hex.EncodeToString(h[:])}

func parseCaptureEnvironment(get func(string)string) (captureEnv,error) {
    var result captureEnv
    if get("GITHUB_REPOSITORY")!="AutoDevJapan/cc-pc-tools-rs"||get("GITHUB_SERVER_URL")!="https://github.com"||get("GITHUB_API_URL")!="https://api.github.com"||get("GITHUB_WORKFLOW_REF")!="AutoDevJapan/cc-pc-tools-rs/.github/workflows/task-runner-capture.yml@refs/heads/main"||get("GITHUB_ACTIONS")!="true"||get("GITHUB_REPOSITORY_ID")!=repositoryID||get("GITHUB_JOB")!=jobKey||get("RUNNER_OS")!="Windows"||get("RUNNER_ARCH")!="X64" {return result,errCapture}
    event:=get("GITHUB_EVENT_NAME")
    if event!="workflow_dispatch"||get("GITHUB_REF")!="refs/heads/main"||get("RUNNER_ENVIRONMENT")!="github-hosted"||get("RUNNER_NAME")==""||get("RUNNER_TEMP")==""||!filepath.IsAbs(get("RUNNER_TEMP")) {return result,errCapture}
    source:=get("GITHUB_SHA")
    run,err:=strconv.ParseInt(get("GITHUB_RUN_ID"),10,64);if err!=nil||run<1{return result,errCapture}
    attempt,err:=strconv.Atoi(get("GITHUB_RUN_ATTEMPT"));if err!=nil||attempt!=1{return result,errCapture}
    checkRun,err:=strconv.ParseInt(get("RUNNER_CAPTURE_CHECK_RUN_ID"),10,64);if err!=nil||checkRun<1{return result,errCapture}
    root:=get("GITHUB_WORKSPACE")
    if get("GITHUB_WORKFLOW_SHA")!=source||!lowerHex(source,40)||root==""||!filepath.IsAbs(root) {return result,errCapture}
    return captureEnv{workspace:filepath.Join(filepath.Clean(root),"producer"),runnerRoot:filepath.Join(filepath.Clean(root),"runner-source"),workflowSource:source,event:event,runID:run,checkRunID:checkRun,attempt:attempt},nil
}

func captureInventory(root string) ([]sourceRecord,error) {
    var result []sourceRecord
    seen:=map[string]bool{}
    total:=int64(0)
    for _,base:=range []string{"unattended-runner"} {
        rootPath:=filepath.Join(root,filepath.FromSlash(base))
        err:=filepath.WalkDir(rootPath,func(name string,d fs.DirEntry,walkErr error) error {
            if walkErr!=nil{return walkErr}
            if d.Type()&os.ModeSymlink!=0 {return errCapture}
            if d.IsDir(){return nil}
            if !d.Type().IsRegular(){return errCapture}
            relative,err:=filepath.Rel(root,name);if err!=nil{return err}
            relative=filepath.ToSlash(relative)
            if path.Clean(relative)!=relative||strings.HasPrefix(relative,"../")||strings.ContainsAny(relative,"\\:") {return errCapture}
            folded:=strings.ToLower(relative);if seen[folded]{return errCapture};seen[folded]=true
            file,err:=os.Open(name);if err!=nil{return err}
            info,statErr:=file.Stat();if statErr!=nil||!info.Mode().IsRegular()||info.Size()<0||info.Size()>sourceLimit {_=file.Close();return errCapture}
            raw,readErr:=io.ReadAll(io.LimitReader(file,sourceLimit+1));closeErr:=file.Close()
            if readErr!=nil||closeErr!=nil||int64(len(raw))!=info.Size() {return errCapture}
            total+=int64(len(raw));if total>totalLimit{return errCapture}
            result=append(result,sourceRecord{Path:relative,Size:int64(len(raw)),SHA:hashBytes(raw),Blob:gitBlob(raw)})
            return nil
        })
        if err!=nil{return nil,captureFailureInputs}
    }
    if len(result)!=185{return nil,captureFailureInputs}
    sort.Slice(result,func(i,j int)bool{return result[i].Path<result[j].Path})
    return result,nil
}
func inventoryDigest(in []sourceRecord) string {raw,_:=json.Marshal(in);return hashBytes(raw)}

func writeExclusive(name string,raw []byte) error {
    f,err:=os.OpenFile(name,os.O_WRONLY|os.O_CREATE|os.O_EXCL,0600);if err!=nil{return err}
    n,writeErr:=f.Write(raw)
    if writeErr==nil&&n!=len(raw){writeErr=io.ErrShortWrite}
    if writeErr==nil{writeErr=f.Sync()}
    closeErr:=f.Close()
    return errors.Join(writeErr,closeErr)
}

func runFixed(ctx context.Context,dir,exe string,args ...string)([]byte,error) {
    cmd:=exec.CommandContext(ctx,exe,args...);cmd.Dir=dir
    cmd.Env=append(cmd.Env,"GIT_TERMINAL_PROMPT=0","GOOS=windows","GOARCH=amd64","GOPROXY=off","GOSUMDB=off")
    if path:=os.Getenv("PATH");path!="" {cmd.Env=append(cmd.Env,"PATH="+path)}
    for _,key:=range []string{"SYSTEMROOT","WINDIR","TEMP","TMP","USERPROFILE","HOME","PROGRAMDATA","PROGRAMFILES","PROGRAMFILES(X86)","LOCALAPPDATA","APPDATA"} {if value:=os.Getenv(key);value!="" {cmd.Env=append(cmd.Env,key+"="+value)}}
    cmd.Env=append(cmd.Env,"GOWORK=off","GOTOOLCHAIN=local","GOFLAGS=","GOENV=off","CGO_ENABLED=0","GIT_CONFIG_NOSYSTEM=1","GIT_CONFIG_GLOBAL=NUL","GIT_NO_REPLACE_OBJECTS=1")
    cmd.WaitDelay=2*time.Second
    var out,diagnostic boundedOutput;out.limit=128<<20;diagnostic.limit=1<<20
    cmd.Stdout=&out;cmd.Stderr=&diagnostic
    err:=cmd.Run()
    clear(diagnostic.data)
    if err!=nil||out.overflow||diagnostic.overflow||ctx.Err()!=nil{clear(out.data);return nil,errCapture}
    return out.data,nil
}
type boundedOutput struct {data []byte;limit int;overflow bool}
func (o *boundedOutput) Write(p []byte)(int,error) {
    n:=len(p);remaining:=o.limit-len(o.data)
    if remaining<n{o.overflow=true;if remaining<0{remaining=0};p=p[:remaining]}
    o.data=append(o.data,p...)
    return n,nil
}

type finalManifest struct {
    Domain string `json:"domain"`
    RepositoryID int64 `json:"repository_id"`
    Source string `json:"source"`
    SourceTree string `json:"source_tree"`
    ModuleTree string `json:"module_tree"`
    ProducerRevision string `json:"producer_revision"`
    RunID int64 `json:"run_id"`
    RunAttempt int `json:"run_attempt"`
    JobID int64 `json:"job_id"`
    CheckRunID int64 `json:"check_run_id"`
    SourceManifestSHA string `json:"source_manifest_sha256"`
    RunnerToolchainSHA string `json:"runner_toolchain_observation_sha256"`
    CompileCommandSHA string `json:"compile_command_sha256"`
    RunnerImageSHA string `json:"runner_image_sha256"`
    OutputName string `json:"output_name"`
    OutputBytes int64 `json:"output_bytes"`
    OutputSHA string `json:"output_sha256"`
    DataAccessGranted bool `json:"data_access_granted"`
    UpdatePerformed bool `json:"update_performed"`
    SendAllowed bool `json:"send_allowed"`
    SourceQuiescenceProved bool `json:"source_quiescence_proved"`
}
type sourceProof struct {
    Domain string `json:"domain"`
    Before captureBefore `json:"before"`
    After captureBefore `json:"after"`
    CompilerExit int `json:"compiler_exit"`
}

func before(ctx context.Context,e captureEnv,out io.Writer) error {
    token:=os.Getenv("GH_TOKEN");if token==""{return captureFailureJobBefore}
    client:=&http.Client{Timeout:20*time.Second,CheckRedirect:func(*http.Request,[]*http.Request)error{return errCapture}}
    jobID,err:=resolveJobID(ctx,e,token,client);if err!=nil{return captureFailureJobBefore}
    first,err:=collectBefore(ctx,e);if err!=nil{return err}
    base:=filepath.Join(os.Getenv("RUNNER_TEMP"),"task-runner-capture")
    if err=os.Mkdir(base,0700);err!=nil{return captureFailurePrepare}
    runDir:=filepath.Join(base,strconv.FormatInt(e.runID,10));attemptDir:=filepath.Join(runDir,strconv.Itoa(e.attempt));dir:=filepath.Join(attemptDir,strconv.FormatInt(jobID,10))
    for _,name:=range []string{runDir,attemptDir,dir} {if err=os.Mkdir(name,0700);err!=nil{return captureFailurePrepare}}
    beforeRaw,err:=json.Marshal(first);if err!=nil{return captureFailurePrepare}
    if err=writeExclusive(filepath.Join(attemptDir,"source-before.json"),beforeRaw);err!=nil{return captureFailurePrepare}
    tempOutput:=filepath.Join(attemptDir,"runner-build.exe");if _,err=os.Lstat(tempOutput);!errors.Is(err,os.ErrNotExist){return captureFailurePrepare}
    command,err:=captureCommandFor(tempOutput);if err!=nil{return captureFailurePrepare}
    canonicalCommand,err:=canonicalCaptureCommand(command,tempOutput);if err!=nil||!reflect.DeepEqual(canonicalCommand,first.CompileCommand){return captureFailurePrepare}
    // Before/after source checks are observations, not proof of an immutable
    // toolchain or a substitute for the later attestation and review gates.
    buildOut,err:=runFixed(ctx,filepath.Join(e.runnerRoot,command.Directory),command.Executable,command.Arguments...);clear(buildOut);if err!=nil{return captureFailureCompile}
    file,err:=os.Open(tempOutput);if err!=nil{return captureFailureBinary}
    info,statErr:=file.Stat();if statErr!=nil||!info.Mode().IsRegular()||info.Size()<1||info.Size()>32<<20 {_=file.Close();return captureFailureBinary}
    raw,readErr:=io.ReadAll(io.LimitReader(file,32<<20+1));if readErr!=nil||int64(len(raw))!=info.Size()||!validRunnerPE(raw){_=file.Close();clear(raw);return captureFailureBinary}
    peFile,peErr:=pe.NewFile(bytes.NewReader(raw));if peErr!=nil||peFile.FileHeader.Machine!=pe.IMAGE_FILE_MACHINE_AMD64 {clear(raw);_=file.Close();return captureFailureBinary};_ = peFile.Close()
    build,buildErr:=buildinfo.Read(bytes.NewReader(raw));if buildErr!=nil||build.Path!="github.com/AutoDevJapan/cc-pc-tools-rs/unattended-runner" {clear(raw);_=file.Close();return captureFailureBinary}
    settings:=map[string]string{};for _,v:=range build.Settings {if _,exists:=settings[v.Key];exists {clear(raw);_=file.Close();return captureFailureBinary};settings[v.Key]=v.Value}
    if settings["vcs.revision"]!=runnerSource||settings["vcs.modified"]!="false"||settings["GOOS"]!="windows"||settings["GOARCH"]!="amd64"||settings["-trimpath"]!="true" {clear(raw);_=file.Close();return captureFailureBinary}
    outputSHA:=hashBytes(raw);outputBytes:=int64(len(raw));clear(raw)
    second,err:=collectBefore(ctx,e);if err!=nil||!reflect.DeepEqual(first,second){_=file.Close();return captureFailureAfter}
    if _,err=file.Seek(0,io.SeekStart);err!=nil {_=file.Close();return captureFailureExport}
    again,err:=io.ReadAll(io.LimitReader(file,32<<20+1));if err!=nil||int64(len(again))!=outputBytes||hashBytes(again)!=outputSHA {clear(again);_=file.Close();return captureFailureExport};clear(again)
    current,pathErr:=os.Lstat(tempOutput);if pathErr!=nil||!current.Mode().IsRegular()||!os.SameFile(info,current) {_=file.Close();return captureFailureExport}
    if _,err=file.Seek(0,io.SeekStart);err!=nil {_=file.Close();return captureFailureExport}
    export,err:=io.ReadAll(io.LimitReader(file,32<<20+1));if err!=nil||int64(len(export))!=outputBytes||hashBytes(export)!=outputSHA {clear(export);_=file.Close();return captureFailureExport}
    if err=writeExclusive(filepath.Join(dir,"unattended-runner.exe"),export);err!=nil {clear(export);_=file.Close();return captureFailureExport}
    copied,copyErr:=os.ReadFile(filepath.Join(dir,"unattended-runner.exe"));if copyErr!=nil||int64(len(copied))!=outputBytes||hashBytes(copied)!=outputSHA {clear(copied);clear(export);_=file.Close();return captureFailureExport};clear(copied);clear(export)
    if err=file.Close();err!=nil{return captureFailureExport}
    afterJob,err:=resolveJobID(ctx,e,token,client);if err!=nil||afterJob!=jobID{return captureFailureJobAfter}
    afterInventory,err:=captureInventory(e.runnerRoot);if err!=nil||!reflect.DeepEqual(first.Inputs,afterInventory){return captureFailureAfter}
    proof,err:=json.Marshal(sourceProof{Domain:"task-runner-gha-source-proof-v1",Before:first,After:second,CompilerExit:0});if err!=nil||len(proof)>8<<20{return captureFailureEvidence}
    proofSHA:=hashBytes(proof);if err=writeExclusive(filepath.Join(dir,"source-proof.json"),proof);err!=nil{return captureFailureEvidence}
    checkProof,err:=os.ReadFile(filepath.Join(dir,"source-proof.json"));if err!=nil||!bytes.Equal(checkProof,proof){return captureFailureEvidence}
    manifest:=finalManifest{Domain:"task-runner-gha-capture-v1",RepositoryID:1406818713,Source:runnerSource,SourceTree:runnerTree,ModuleTree:runnerModuleTree,ProducerRevision:e.workflowSource,RunID:e.runID,RunAttempt:e.attempt,JobID:jobID,CheckRunID:e.checkRunID,SourceManifestSHA:proofSHA,RunnerToolchainSHA:first.RunnerToolchainObservationSHA,CompileCommandSHA:first.CompileCommandSHA,RunnerImageSHA:first.RunnerImageSHA,OutputName:"unattended-runner.exe",OutputBytes:outputBytes,OutputSHA:outputSHA}
    capture,err:=json.Marshal(manifest);if err!=nil||len(capture)>64<<10{return captureFailureEvidence}
    if ctx.Err()!=nil{return captureFailureEvidence}
    if err=writeExclusive(filepath.Join(dir,"capture.json"),capture);err!=nil{return captureFailureEvidence}
    checkCapture,err:=os.ReadFile(filepath.Join(dir,"capture.json"));if err!=nil||!bytes.Equal(checkCapture,capture){return captureFailureEvidence}
    artifactName:=fmt.Sprintf("task-runner-software-%d-%d-%d",e.runID,e.attempt,jobID)
    projection:=fmt.Sprintf("artifact-directory=%s\nartifact-name=%s\njob-id=%d\nrunner-sha256=%s\ncapture-sha256=%s\nsource-manifest-sha256=%s\n",dir,artifactName,jobID,outputSHA,hashBytes(capture),proofSHA)
    if ctx.Err()!=nil{return captureFailureOutput}
    outputPath:=os.Getenv("GITHUB_OUTPUT");if outputPath==""||!filepath.IsAbs(outputPath)||strings.ContainsAny(dir,"\r\n") {return captureFailureOutput}
    outputFile,openErr:=os.OpenFile(outputPath,os.O_WRONLY|os.O_APPEND,0);if openErr!=nil{return captureFailureOutput}
    n,writeErr:=io.WriteString(outputFile,projection);closeErr:=outputFile.Close();if writeErr!=nil||closeErr!=nil||n!=len(projection){return captureFailureOutput}
    message:="task runner capture completed\n"
    n,err=io.WriteString(out,message);if err!=nil||n!=len(message)||ctx.Err()!=nil{return captureFailureOutput};return nil
}

func bytesTrimSpace(v []byte) []byte {return []byte(strings.TrimSpace(string(v)))}

func run(args []string,out io.Writer) int {
    if len(args)!=0 {return 2}
	env, err := parseCaptureEnvironment(os.Getenv)
	if err != nil {
		return reportCaptureFailure(out, captureFailureEnvironment)
	}
    parent,stop:=signal.NotifyContext(context.Background(),os.Interrupt);defer stop()
    ctx,cancel:=context.WithTimeout(parent,10*time.Minute);defer cancel()
	if err = before(ctx, env, out); err != nil {
		return reportCaptureFailure(out, err)
	}
    return 0
}
func main(){os.Exit(run(os.Args[1:],os.Stdout))}

func gitBlob(raw []byte) string {
    h:=sha1.New();_,_=fmt.Fprintf(h,"blob %d\x00",len(raw));_,_=h.Write(raw);return hex.EncodeToString(h.Sum(nil))
}

// Compare all selected Git tree entries and archive bytes with the inventory
// captured from the checked-out build inputs. No file names from the archive
// are written to disk. A successful comparison is only source evidence.
func verifySourceTree(records []sourceRecord,tree,archive []byte,revision string) error {
    if !lowerHex(revision,40)||len(records)==0||len(records)>4096||len(tree)>8<<20||len(archive)>128<<20{return errCapture}
    expected:=make(map[string]sourceRecord,len(records));for _,r:=range records {if expected[r.Path].Path!="" {return errCapture};expected[r.Path]=r}
    blobs:=make(map[string]string,len(records));folded:=map[string]bool{}
    if len(tree)==0||tree[len(tree)-1]!=0{return errCapture}
    for _,entry:=range bytes.Split(tree,[]byte{0}) {
        if len(entry)==0 {continue}
        pair:=bytes.SplitN(entry,[]byte{'\t'},2);if len(pair)!=2{return errCapture}
        fields:=strings.Fields(string(pair[0]));name:=string(pair[1])
        if len(fields)!=3||fields[0]!="100644"||fields[1]!="blob"||!lowerHex(fields[2],40)||expected[name].Path==""||expected[name].Blob!=fields[2]||folded[strings.ToLower(name)] {return errCapture}
        folded[strings.ToLower(name)]=true;blobs[name]=fields[2]
    }
    if len(blobs)!=len(expected){return errCapture}
    seen:=map[string]bool{};reader:=tar.NewReader(bytes.NewReader(archive))
    for {
        hdr,err:=reader.Next();if err==io.EOF{break};if err!=nil{return errCapture}
        if hdr.Typeflag==tar.TypeDir {
            dir:=strings.TrimSuffix(hdr.Name,"/")+"/";matched:=false;for name:=range expected {if strings.HasPrefix(name,dir){matched=true;break}};if !matched{return errCapture};continue
        }
        if hdr.Typeflag==tar.TypeXGlobalHeader {if len(hdr.PAXRecords)!=1||hdr.PAXRecords["comment"]!=revision{return errCapture};continue}
        record,ok:=expected[hdr.Name];if !ok||seen[hdr.Name]||hdr.Typeflag!=tar.TypeReg||hdr.Size<0||hdr.Size>sourceLimit{return errCapture}
        raw,err:=io.ReadAll(io.LimitReader(reader,sourceLimit+1));if err!=nil||int64(len(raw))!=hdr.Size||gitBlob(raw)!=blobs[hdr.Name] {return errCapture}
        if int64(len(raw))!=record.Size||hashBytes(raw)!=record.SHA {return errCapture}
        seen[hdr.Name]=true
    }
    if len(seen)!=len(expected){return errCapture};return nil
}

// This known API-version notice form does not imply another response page.
// Header names are case-insensitive; repeated fields, pagination and other
// link relations are not an authority to combine or select response pages.
func captureJobsSinglePageHeaders(headers http.Header) bool {
	links := 0
	for name, values := range headers {
		if !strings.EqualFold(name, "Link") {
			continue
		}
		links++
		if links != 1 || len(values) != 1 {
			return false
		}
		parts := strings.Split(values[0], ";")
		if len(parts) != 3 {
			return false
		}
		if strings.Trim(parts[0], " \t") != "<https://docs.github.com/en/rest/about-the-rest-api/api-versions>" ||
			strings.Trim(parts[1], " \t") != "rel=\"deprecation\"" ||
			strings.Trim(parts[2], " \t") != "type=\"text/html\"" {
			return false
		}
	}
	return true
}

type captureJobEntry struct {
	ID          int64
	RunID       int64
	HeadSHA     string
	Name        string
	Status      string
	CheckRunURL string
}

type captureJobsPage struct {
	Total int
	Jobs  []captureJobEntry
}

// Check critical names before projecting them into typed values. Unknown API
// additions remain opaque JSON and cannot alter the selected critical fields.
func captureJobCriticalFields(raw []byte, names []string) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	open, err := decoder.Token()
	if err != nil || open != json.Delim('{') {
		return nil, errCapture
	}
	fields := make(map[string]json.RawMessage, len(names))
	for decoder.More() {
		token, err := decoder.Token()
		name, ok := token.(string)
		if err != nil || !ok {
			return nil, errCapture
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil, errCapture
		}
		for _, critical := range names {
			if !strings.EqualFold(name, critical) {
				continue
			}
			if name != critical {
				return nil, errCapture
			}
			if _, duplicate := fields[critical]; duplicate {
				return nil, errCapture
			}
			if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
				return nil, errCapture
			}
			fields[critical] = value
		}
	}
	close, err := decoder.Token()
	if err != nil || close != json.Delim('}') ||
		decoder.Decode(new(any)) != io.EOF || len(fields) != len(names) {
		return nil, errCapture
	}
	return fields, nil
}

func decodeCaptureJobsPage(raw []byte) (captureJobsPage, error) {
	var page captureJobsPage
	if len(raw) > 2<<20 {
		return page, errCapture
	}
	envelope, err := captureJobCriticalFields(raw, []string{"total_count", "jobs"})
	if err != nil || json.Unmarshal(envelope["total_count"], &page.Total) != nil ||
		page.Total < 0 || page.Total > 100 {
		return captureJobsPage{}, errCapture
	}
	var entries []json.RawMessage
	if json.Unmarshal(envelope["jobs"], &entries) != nil ||
		page.Total != len(entries) || len(entries) > 100 {
		return captureJobsPage{}, errCapture
	}
	// Every row belongs to one normalized page, including rows not selected below.
	seenIDs := make(map[int64]struct{}, len(entries))
	for _, entry := range entries {
		fields, err := captureJobCriticalFields(entry, []string{
			"id", "run_id", "head_sha", "name", "status", "check_run_url",
		})
		if err != nil {
			return captureJobsPage{}, errCapture
		}
		var job captureJobEntry
		if json.Unmarshal(fields["id"], &job.ID) != nil ||
			json.Unmarshal(fields["run_id"], &job.RunID) != nil ||
			json.Unmarshal(fields["head_sha"], &job.HeadSHA) != nil ||
			json.Unmarshal(fields["name"], &job.Name) != nil ||
			json.Unmarshal(fields["status"], &job.Status) != nil ||
			json.Unmarshal(fields["check_run_url"], &job.CheckRunURL) != nil {
			return captureJobsPage{}, errCapture
		}
		if job.ID <= 0 {
			return captureJobsPage{}, errCapture
		}
		if _, duplicate := seenIDs[job.ID]; duplicate {
			return captureJobsPage{}, errCapture
		}
		seenIDs[job.ID] = struct{}{}
		page.Jobs = append(page.Jobs, job)
	}
	return page, nil
}

// resolveJobID uses the authenticated jobs API for this exact run attempt.
// The workflow supplies its own check_run_id; a job name/key alone is not ID.
func resolveJobID(ctx context.Context,e captureEnv,token string,client *http.Client) (int64,error) {
    if ctx==nil||ctx.Err()!=nil||token==""||client==nil||e.runID<1||e.attempt<1||e.checkRunID<1 {return 0,errCapture}
    endpoint:=fmt.Sprintf("https://api.github.com/repos/AutoDevJapan/cc-pc-tools-rs/actions/runs/%d/attempts/%d/jobs?per_page=100",e.runID,e.attempt)
    req,err:=http.NewRequestWithContext(ctx,http.MethodGet,endpoint,nil);if err!=nil{return 0,errCapture}
    req.Header.Set("Authorization","Bearer "+token);req.Header.Set("Accept","application/vnd.github+json");req.Header.Set("X-GitHub-Api-Version","2022-11-28")
    response,err:=client.Do(req);if err!=nil{return 0,errCapture}
    if response.StatusCode!=http.StatusOK||!captureJobsSinglePageHeaders(response.Header) {_=response.Body.Close();return 0,errCapture}
    raw,err:=io.ReadAll(io.LimitReader(response.Body,2<<20+1));closeErr:=response.Body.Close();if err!=nil||closeErr!=nil||len(raw)>2<<20{return 0,errCapture};defer clear(raw)
    envelope,err:=decodeCaptureJobsPage(raw);if err!=nil{return 0,errCapture}
    expected:=fmt.Sprintf("https://api.github.com/repos/AutoDevJapan/cc-pc-tools-rs/check-runs/%d",e.checkRunID)
    var id int64;matches:=0
    for _,job:=range envelope.Jobs {if job.RunID==e.runID&&job.HeadSHA==e.workflowSource&&job.Name=="Task runner software artifact"&&job.Status=="in_progress"&&job.CheckRunURL==expected&&job.ID>0 {id=job.ID;matches++}}
    if matches!=1||ctx.Err()!=nil{return 0,errCapture};return id,nil
}

func captureCommandFor(output string) (captureCommand,error) {
    if output==""||!filepath.IsAbs(output){return captureCommand{},errCapture}
    return captureCommand{Directory:"unattended-runner",Executable:"go",Arguments:[]string{"build","-mod=readonly","-pgo=off","-trimpath","-o",output,"."}},nil
}

func canonicalCaptureCommand(command captureCommand,output string) (captureCommand,error) {
    if command.Directory!="unattended-runner"||command.Executable!="go"||len(command.Arguments)!=7||command.Arguments[0]!="build"||command.Arguments[1]!="-mod=readonly"||command.Arguments[2]!="-pgo=off"||command.Arguments[3]!="-trimpath"||command.Arguments[4]!="-o"||command.Arguments[5]!=output||command.Arguments[6]!="."||filepath.Base(output)!="runner-build.exe" {return captureCommand{},errCapture}
    result:=command;result.Arguments=append([]string(nil),command.Arguments...);result.Arguments[5]="<fixed-attempt-directory>/runner-build.exe";return result,nil
}

// The standard toolchain capture is bounded and returns a digest of explicit
// observations, not a claim that every toolchain DLL/cache byte is proven.
func captureBuildGraph(ctx context.Context,root string) ([]byte,error) {
    return runFixed(ctx,filepath.Join(root,"unattended-runner"),"go","list","-deps","-json","-mod=readonly",".")
}

func validRunnerPE(raw []byte) bool {
    if len(raw)<64||raw[0]!='M'||raw[1]!='Z'{return false}
    off:=uint64(binary.LittleEndian.Uint32(raw[0x3c:]));if off+6>uint64(len(raw)){return false}
    return bytes.Equal(raw[off:off+4],[]byte{'P','E',0,0})&&binary.LittleEndian.Uint16(raw[off+4:off+6])==0x8664
}

func checkCaptureSourceAncestry(ctx context.Context, dir, source, producer string) error {
	if _, err := runFixed(ctx, dir, "git", "merge-base", "--is-ancestor", source, producer); err != nil {
		return captureFailureAncestry
	}
	return nil
}

// Each phase is independently recaptured from the fixed checkout. Observed
// runner/toolchain values are evidence, not complete local execution authority.
func collectBefore(ctx context.Context,e captureEnv) (captureBefore,error) {
    var zero captureBefore
    producer,err:=runFixed(ctx,e.workspace,"git","rev-parse","HEAD");if err!=nil||strings.TrimSpace(string(producer))!=e.workflowSource{return zero,captureFailureCheckout}
    head,err:=runFixed(ctx,e.runnerRoot,"git","rev-parse","HEAD");if err!=nil||strings.TrimSpace(string(head))!=runnerSource{return zero,captureFailureCheckout}
    treeID,err:=runFixed(ctx,e.runnerRoot,"git","rev-parse","HEAD^{tree}");if err!=nil||strings.TrimSpace(string(treeID))!=runnerTree{return zero,captureFailureCheckout}
    if err = checkCaptureSourceAncestry(ctx, e.workspace, runnerSource, e.workflowSource); err != nil {
        return zero, err
    }
    status,err:=runFixed(ctx,e.runnerRoot,"git","status","--porcelain=v1","--untracked-files=all","--","unattended-runner");if err!=nil||len(bytesTrimSpace(status))!=0{return zero,captureFailureCheckout}
    producerStatus,err:=runFixed(ctx,e.workspace,"git","status","--porcelain=v1","--untracked-files=all","--","tools/task-runner-capture",".github/workflows/task-runner-capture.yml");if err!=nil||len(bytesTrimSpace(producerStatus))!=0{return zero,captureFailureCheckout}
    moduleTree,err:=runFixed(ctx,e.runnerRoot,"git","rev-parse","HEAD:unattended-runner");if err!=nil||strings.TrimSpace(string(moduleTree))!=runnerModuleTree{return zero,captureFailureInputs}
    inventory,err:=captureInventory(e.runnerRoot);if err!=nil{return zero,err}
    tree,err:=runFixed(ctx,e.runnerRoot,"git","ls-tree","-r","-z",runnerSource,"--","unattended-runner");if err!=nil{return zero,captureFailureInputs}
    archive,err:=runFixed(ctx,e.runnerRoot,"git","archive","--format=tar",runnerSource,"--","unattended-runner");if err!=nil{return zero,captureFailureInputs}
    if verifySourceTree(inventory,tree,archive,runnerSource)!=nil{return zero,captureFailureInputs}
    // Preliminary package enumeration may populate the hosted Go cache; its
    // JSON projection, rather than its volatile build paths, is compared.
    graph,err:=captureBuildGraph(ctx,e.runnerRoot);if err!=nil{return zero,captureFailureGraph}
    graphCanonical,err:=canonicalGraph(graph,e.runnerRoot);if err!=nil{return zero,captureFailureGraph}
    if err=checkGraphInputs(graphCanonical,inventory);err!=nil{return zero,captureFailureGraph}
    version,err:=runFixed(ctx,e.runnerRoot,"go","version");if err!=nil{return zero,captureFailureToolchain}
    goEnv,err:=runFixed(ctx,e.runnerRoot,"go","env","-json","GOOS","GOARCH","GOVERSION","GOROOT","GOTOOLCHAIN","GOWORK","GOFLAGS","CGO_ENABLED","GOMODCACHE","GOCACHE","GOPROXY","GOSUMDB");if err!=nil{return zero,captureFailureToolchain}
    var env map[string]string;if json.Unmarshal(goEnv,&env)!=nil||env["GOOS"]!="windows"||env["GOARCH"]!="amd64"||env["GOTOOLCHAIN"]!="local"||env["GOWORK"]!="off"||env["GOFLAGS"]!=""||env["CGO_ENABLED"]!="0" {return zero,captureFailureToolchain}
    env["GOROOT"]="<runner-goroot>";env["GOMODCACHE"]="<runner-module-cache>";env["GOCACHE"]="<runner-build-cache>"
    command:=captureCommand{Directory:"unattended-runner",Executable:"go",Arguments:[]string{"build","-mod=readonly","-pgo=off","-trimpath","-o","<fixed-attempt-directory>/runner-build.exe","."}};commandRaw,_:=json.Marshal(command)
    image:=runnerObservation{OS:os.Getenv("ImageOS"),Version:os.Getenv("ImageVersion"),RunnerOS:os.Getenv("RUNNER_OS"),RunnerArch:os.Getenv("RUNNER_ARCH")};if image.OS==""||image.Version=="" {return zero,captureFailureToolchain};imageRaw,err:=json.Marshal(image);if err!=nil{return zero,captureFailureToolchain}
    observation,err:=json.Marshal(struct{Version string `json:"version"`;Env map[string]string `json:"env"`}{strings.TrimSpace(string(version)),env});if err!=nil{return zero,captureFailureToolchain}
    return captureBefore{Domain:"task-runner-gha-source-before-v1",RepositoryID:1406818713,Source:runnerSource,SourceTree:runnerTree,ModuleTree:runnerModuleTree,ProducerRevision:e.workflowSource,RunID:e.runID,RunAttempt:e.attempt,CheckRunID:e.checkRunID,Event:e.event,InventorySHA:inventoryDigest(inventory),BuildGraphSHA:hashBytes(graphCanonical),BuildGraph:graphCanonical,SourceTreeBefore:strings.TrimSpace(string(treeID)),GitTreeSHA:hashBytes(tree),GitArchiveSHA:hashBytes(archive),RunnerToolchainObservationSHA:hashBytes(observation),RunnerToolchainObservation:observation,RunnerImageSHA:hashBytes(imageRaw),RunnerImage:image,CompileCommandSHA:hashBytes(commandRaw),CompileCommand:command,Inputs:inventory},nil
}

type graphModule struct {Path,Version,Sum,GoModSum string;Main bool;Replace *graphModule}
type graphPackage struct {
    ImportPath string
    Standard bool
    Module *graphModule
    Error *json.RawMessage
    DepsErrors []json.RawMessage
    GoFiles,CgoFiles,CFiles,CXXFiles,HFiles,SFiles,SysoFiles,EmbedFiles []string
    Imports []string
}
func canonicalGraph(raw []byte,root string) ([]byte,error) {
    dec:=json.NewDecoder(bytes.NewReader(raw));var objects []graphPackage;seen:=map[string]bool{}
    for {var item graphPackage;err:=dec.Decode(&item);if err==io.EOF{break};if err!=nil||item.ImportPath==""||item.Error!=nil||len(item.DepsErrors)!=0||seen[item.ImportPath]{return nil,errCapture};seen[item.ImportPath]=true;objects=append(objects,item);if len(objects)>4096{return nil,errCapture}}
    if len(objects)==0||root==""{return nil,errCapture};sort.Slice(objects,func(i,j int)bool{return objects[i].ImportPath<objects[j].ImportPath})
    encoded,err:=json.Marshal(objects);if err!=nil||len(encoded)>8<<20{return nil,errCapture};return encoded,nil
}


// Application inputs are this one flat standard-library-only module. SDK/cache
// observations remain separate from repository input proof and update authority.
func checkGraphInputs(raw []byte,records []sourceRecord) error {
    var packages []graphPackage
    if json.Unmarshal(raw,&packages)!=nil||len(packages)==0{return errCapture}
    known:=map[string]bool{}
    for _,r:=range records {if r.Path==""||known[r.Path]{return errCapture};known[r.Path]=true}
    const mainModule="github.com/AutoDevJapan/cc-pc-tools-rs/unattended-runner"
    mainCount:=0
    for _,pkg:=range packages {
        if pkg.Standard {continue}
        if pkg.ImportPath!=mainModule||pkg.Module==nil||!pkg.Module.Main||pkg.Module.Path!=mainModule||pkg.Module.Version!=""||pkg.Module.Replace!=nil {return errCapture}
        mainCount++
        if len(pkg.GoFiles)==0||len(pkg.CgoFiles)+len(pkg.CFiles)+len(pkg.CXXFiles)+len(pkg.HFiles)+len(pkg.SFiles)+len(pkg.SysoFiles)+len(pkg.EmbedFiles)!=0 {return errCapture}
        seen:=map[string]bool{}
        for _,name:=range pkg.GoFiles {
            if path.Base(name)!=name||strings.ContainsAny(name,"\\:")||!strings.HasSuffix(name,".go")||strings.HasSuffix(name,"_test.go")||seen[strings.ToLower(name)]||!known["unattended-runner/"+name] {return errCapture}
            seen[strings.ToLower(name)]=true
        }
    }
    if mainCount!=1||!known["unattended-runner/go.mod"] {return errCapture}
    return nil
}

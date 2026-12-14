//go:build windows

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// This input-free reader identifies one previously observed installed program.
// It does not admit client-records, update a file, or issue a data-access grant.
const installedGuardPath = "D:/CC/Tools/client-records/scrub391.exe"
const installedGuardSHA = "b7a1f024f03ec600ada7aa0b28d435b022cd9f4cd384a31cacf67a80b5e355cb"
const installedGuardRevision = "921a071838eaf459d3a95beca6069bce8713f0bf"

// The accepted predecessor recorded a dirty build. Its exact PE hash and
// reviewed original input proof remain the authority, never dirty metadata alone.
const installedGuardModified = "true"
const installedGuardModule = "github.com/AutoDevJapan/cc-pc-tools-rs/repair-guard"

type softwareIdentity struct {
	Volume  string `json:"volume"`
	FileID  string `json:"file_id"`
	Created string `json:"created"`
}

type softwareObservation struct {
	Verified          bool              `json:"verified"`
	Domain            string            `json:"domain,omitempty"`
	SHA256            string            `json:"sha256,omitempty"`
	Bytes             int               `json:"bytes,omitempty"`
	SourceRevision    string            `json:"source_revision,omitempty"`
	Identity          *softwareIdentity `json:"identity,omitempty"`
	DataAccessGranted bool              `json:"data_access_granted"`
	UpdatePerformed   bool              `json:"update_performed"`
}

func pinnedBuildMatches(raw []byte, expectedSHA string, read func([]byte) (*debug.BuildInfo, error)) bool {
	digest := sha256.Sum256(raw)
	if hex.EncodeToString(digest[:]) != expectedSHA {
		return false
	}
	info, err := read(raw)
	if err != nil || info.Path != installedGuardModule {
		return false
	}
	settings := map[string]string{}
	for _, s := range info.Settings {
		if _, exists := settings[s.Key]; exists {
			return false
		}
		settings[s.Key] = s.Value
	}
	return settings["vcs"] == "git" && settings["vcs.revision"] == installedGuardRevision && settings["vcs.modified"] == installedGuardModified && settings["GOOS"] == "windows" && settings["GOARCH"] == "amd64"
}

func handlePath(handle syscall.Handle) (string, bool) {
	buffer := make([]uint16, 32768)
	n, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("GetFinalPathNameByHandleW").Call(uintptr(handle), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)), 0)
	if n == 0 || n >= uintptr(len(buffer)) {
		return "", false
	}
	s := syscall.UTF16ToString(buffer[:n])
	s = strings.TrimPrefix(s, `\\?\`)
	return filepath.Clean(s), true
}

func openPlain(path string, directory bool) (syscall.Handle, bool) {
	handle, err := openPlainDetailed(path, directory)
	return handle, err == nil
}

func openPlainDetailed(path string, directory bool) (syscall.Handle, error) {
	ptr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, errUpdateObject
	}
	access, share, flags := uint32(syscall.GENERIC_READ), uint32(syscall.FILE_SHARE_READ), uint32(0x00200000)
	if directory {
		access = 0x80
		share = syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE
		flags |= 0x02000000
	}
	h, err := syscall.CreateFile(ptr, access, share, nil, syscall.OPEN_EXISTING, flags, 0)
	if err != nil {
		return 0, errUpdateObject
	}
	var info syscall.ByHandleFileInformation
	actual, ok := handlePath(h)
	if !ok || !strings.EqualFold(actual, filepath.Clean(path)) || syscall.GetFileInformationByHandle(h, &info) != nil || info.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 || (info.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0) != directory || !directory && info.NumberOfLinks != 1 {
		return 0, finishSoftwareAcquisition(errUpdateObject, &softwareOwnedHandle{handle:h})
	}
	return h, nil
}

// Parents are retained without delete sharing before the child is opened.
// The file excludes write/delete sharing until the verified bytes are consumed.
func withPinnedSoftware(path string, consume func([]byte, softwareIdentity) bool) bool {
	var parents []string
	for p := filepath.Dir(path); ; p = filepath.Dir(p) {
		parents = append(parents, p)
		if filepath.Dir(p) == p {
			break
		}
	}
	var handles []syscall.Handle
	defer func() {
		for i := len(handles) - 1; i >= 0; i-- {
			syscall.CloseHandle(handles[i])
		}
	}()
	for i := len(parents) - 1; i >= 0; i-- {
		h, ok := openPlain(parents[i], true)
		if !ok {
			return false
		}
		handles = append(handles, h)
	}
	h, ok := openPlain(path, false)
	if !ok {
		return false
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || stat.Size() <= 0 || stat.Size() > 64<<20 {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(f, 64<<20+1))
	if err != nil || int64(len(raw)) != stat.Size() {
		return false
	}
	var info syscall.ByHandleFileInformation
	if syscall.GetFileInformationByHandle(h, &info) != nil {
		return false
	}
	id := softwareIdentity{fmt.Sprint(info.VolumeSerialNumber), fmt.Sprint(uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)), fmt.Sprint(uint64(info.CreationTime.HighDateTime)<<32 | uint64(info.CreationTime.LowDateTime))}
	return consume(raw, id)
}

func observeInstalledGuard() softwareObservation {
	result := softwareObservation{}
	withPinnedSoftware(installedGuardPath, func(raw []byte, id softwareIdentity) bool {
		if !pinnedBuildMatches(raw, installedGuardSHA, func(b []byte) (*debug.BuildInfo, error) { return buildinfo.Read(bytes.NewReader(b)) }) {
			return false
		}
		result = softwareObservation{Verified: true, Domain: "owner-refresh-known-guard-software-v1", SHA256: installedGuardSHA, Bytes: len(raw), SourceRevision: installedGuardRevision, Identity: &id}
		return true
	})
	return result
}

func run(args []string, out io.Writer, observe func() softwareObservation, operations ...updateOperations) int {
	if len(args) > 0 && args[0] == "--capture-unslop-release" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		return runUnslopPurpose(ctx, args, out, unslopPurposeRuntime{captureFactory: normalUnslopProducerFactory()})
	}
	if len(args) > 0 && args[0] == dsRunnerWorkerFlag {
		return runDSRunnerMaintenanceWorker(args, out)
	}
	if len(args) == 1 && (args[0] == "--verify-ds-runner-capture" || args[0] == "--verify-ds-runner-update" || args[0] == "--prepare-ds-runner-update" || args[0] == "--apply-ds-runner-update") {
		return runDSRunnerMaintenance(args, out)
	}
	if len(args) == 1 && (args[0] == "--export-mp4-ask-software" || args[0] == "--export-mp4-runner-software") {
		kind := "ask"
		if args[0] == "--export-mp4-runner-software" {
			kind = "runner"
		}
		build, _ := mp4BuildPlan(kind)
		return runSoftwareBuildArtifact(build, []string{"--mp4-build-worker", kind}, out)
	}
	if len(args) == 1 && isMP4SoftwareFlag(args[0]) {
		return runMP4Software(args[0], out)
	}
	if len(args) > 0 && args[0] == "--export-ask-cargo-output" {
		return runAskBuildArtifact(args, out)
	}
	if len(args) == 1 && args[0] == ghaFreshInspectionFlag {
		return runGHAFreshInspection(args, out)
	}
	if len(args) == 1 && args[0] == guardSoftwareInspectionFlag {
		return runGuardSoftwareInspection(args, out)
	}
	if len(args) == 1 && args[0] == ghaFreshUpdateFlag {
		return runGHAFreshUpdate(args, out)
	}
	if len(args) > 0 && (args[0] == ghaFreshWorkerFlag || args[0] == guardSoftwareWorkerFlag || args[0] == "--ask-software-worker" || args[0] == "--ask-software-inspection-worker" || args[0] == "--ask-build-worker" || args[0] == "--mp4-software-worker" || args[0] == "--mp4-inspection-worker" || args[0] == "--mp4-build-worker") {
		return runAskWorker(args, out)
	}
	if len(args) == 1 && (args[0] == "--verify-ask-privacy-update" || args[0] == "--prepare-ask-privacy-update") {
		ops := updateOperations{verify: func() updateResult {
			return supervisedAskSoftware(false)
		}, prepare: func() updateResult {
			return supervisedAskSoftware(true)
		}}
		if len(operations) == 1 {
			ops = operations[0]
		}
		return runAskSoftware(args, out, ops)
	}
	if len(args) == 1 && (args[0] == "--verify-refresh-guard-update" || args[0] == "--prepare-refresh-guard-update") {
		op := updateOperations{verify: observeFixedUpdate, prepare: prepareFixedUpdate}
		if len(operations) == 1 {
			op = operations[0]
		}
		return runUpdate(args, out, op)
	}
	if len(args) != 1 || args[0] != "--verify-installed-refresh-guard" {
		_ = json.NewEncoder(out).Encode(softwareObservation{})
		return 2
	}
	r := observe()
	if !r.Verified {
		r = softwareObservation{}
	}
	if json.NewEncoder(out).Encode(r) != nil || !r.Verified {
		return 1
	}
	return 0
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, observeInstalledGuard)) }

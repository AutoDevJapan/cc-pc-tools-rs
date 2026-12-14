//go:build windows

package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
)

const rustToolchainVersion = "1.95.0"
const rustToolchainHost = "x86_64-pc-windows-msvc"
const rustToolchainName = rustToolchainVersion + "-" + rustToolchainHost
const rustToolchainManifestSHA = "821ff14e4c4a1cbe1e8915f35aff0a3fbbdf8d293ad48ab8f31e3b0440c581f9"

// Public release metadata, not hashes or qualification of the installed files.
// This fixed projection is from channel-rust-1.95.0.toml, date 2026-04-16.
const rustToolchainCargoURL = "https://static.rust-lang.org/dist/2026-04-16/cargo-1.95.0-x86_64-pc-windows-msvc.tar.gz"
const rustToolchainCargoArchiveSHA = "2d68113a00b98f0dec6d0e8473f82e08cec00c392115933a57dbfe9d3c8b2d8c"
const rustToolchainRustcURL = "https://static.rust-lang.org/dist/2026-04-16/rustc-1.95.0-x86_64-pc-windows-msvc.tar.gz"
const rustToolchainRustcArchiveSHA = "b1101cba184fda0da47658772d04423fdb86cc9ed888cac3b29d0e9f55faec53"
const rustToolchainStdURL = "https://static.rust-lang.org/dist/2026-04-16/rust-std-1.95.0-x86_64-pc-windows-msvc.tar.gz"
const rustToolchainStdArchiveSHA = "aa56f95b4817f562c0ada0abee3511a802a948303404e8fc872d0371ae0693fc"

type rustToolchainComponent struct {
	Name, URL, ArchiveSHA, ExecutableSHA string
}

// ExecutableSHA is derived by the provider from the authenticated component
// payload. Matching this struct cannot authenticate its producer by itself.
type rustToolchainOrigin struct {
	Version, Host, ManifestSHA string
	Components                 [3]rustToolchainComponent
}

// The continuing owner supplies this policy independently of the held records.
type rustToolchainRoots struct {
	install, physical string
}

func (r rustToolchainRoots) valid() bool {
	for _, root := range [2]string{r.install, r.physical} {
		if len(root) <= 3 || len(filepath.VolumeName(root)) != 2 || !filepath.IsAbs(root) ||
			filepath.ToSlash(filepath.Clean(root)) != root || strings.ContainsAny(root[2:], "<>:\"|?*\x00") {
			return false
		}
	}
	return !strings.EqualFold(r.install, r.physical)
}

func (r rustToolchainRoots) matches(alias rustToolchainAlias) bool {
	return alias.InstallRoot == r.install && alias.PhysicalRoot == r.physical
}

type rustToolchainAlias struct {
	InstallRoot, PhysicalRoot                       string
	AliasIdentity, ResolvedIdentity, TargetIdentity softwareIdentity
	AliasACLSHA, TargetACLSHA                       string
}

type rustToolchainHeldFile struct {
	InstallPath, PhysicalPath    string
	Identity, ViaInstallIdentity softwareIdentity
	ACLSHA                       string
	Raw                          []byte
}

// Borrow this view only while the admitted toolchain lease owns its files.
type rustToolchainHeld struct {
	Origin       rustToolchainOrigin
	Alias        rustToolchainAlias
	Cargo, Rustc rustToolchainHeldFile
	Recheck      func(context.Context) error
}

// This is a pure consistency check, not an origin authenticator or a grant.
// The provider's qualification precedes construction of the held inputs; a
// caller-supplied path, digest or fabricated provider cannot establish it.
func rustToolchainInputsMatch(h rustToolchainHeld, roots rustToolchainRoots) bool {
	if !roots.valid() || h.Recheck == nil || h.Origin.Version != rustToolchainVersion || h.Origin.Host != rustToolchainHost || h.Origin.ManifestSHA != rustToolchainManifestSHA {
		return false
	}
	expected := [3]rustToolchainComponent{
		{Name: "cargo", URL: rustToolchainCargoURL, ArchiveSHA: rustToolchainCargoArchiveSHA},
		{Name: "rustc", URL: rustToolchainRustcURL, ArchiveSHA: rustToolchainRustcArchiveSHA},
		{Name: "rust-std", URL: rustToolchainStdURL, ArchiveSHA: rustToolchainStdArchiveSHA},
	}
	for i, component := range h.Origin.Components {
		if component.Name != expected[i].Name || component.URL != expected[i].URL || component.ArchiveSHA != expected[i].ArchiveSHA {
			return false
		}
		if i < 2 {
			if !rustToolchainSHA(component.ExecutableSHA) {
				return false
			}
		} else if component.ExecutableSHA != "" {
			return false
		}
	}
	a := h.Alias
	if !roots.matches(a) || !rustToolchainIdentity(a.AliasIdentity) || !rustToolchainIdentity(a.TargetIdentity) || a.ResolvedIdentity != a.TargetIdentity || a.AliasIdentity == a.TargetIdentity || !rustToolchainSHA(a.AliasACLSHA) || !rustToolchainSHA(a.TargetACLSHA) {
		return false
	}
	if h.Cargo.Identity == h.Rustc.Identity {
		return false
	}
	for i, file := range [2]rustToolchainHeldFile{h.Cargo, h.Rustc} {
		leaf := expected[i].Name + ".exe"
		suffix := "/toolchains/" + rustToolchainName + "/bin/" + leaf
		if file.InstallPath != roots.install+suffix || file.PhysicalPath != roots.physical+suffix || !rustToolchainIdentity(file.Identity) || file.ViaInstallIdentity != file.Identity || file.Identity.Volume != a.TargetIdentity.Volume || !rustToolchainSHA(file.ACLSHA) || len(file.Raw) == 0 || len(file.Raw) > 64<<20 {
			return false
		}
		if digest(file.Raw) != h.Origin.Components[i].ExecutableSHA {
			return false
		}
	}
	return true
}

func rustToolchainIdentity(id softwareIdentity) bool {
	return rustToolchainDecimal(id.Volume, 32, true) && rustToolchainDecimal(id.FileID, 64, false) && rustToolchainDecimal(id.Created, 64, false)
}

func rustToolchainDecimal(s string, bits int, zero bool) bool {
	v, err := strconv.ParseUint(s, 10, bits)
	return err == nil && (zero || v != 0) && strconv.FormatUint(v, 10) == s
}

func rustToolchainSHA(s string) bool {
	if len(s) != 64 || s == strings.Repeat("0", 64) {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// This private purpose is made by the normal Unslop controller. It is never
// decoded from a command-line argument, environment value or caller proof.
type unslopToolchainPurpose struct {
	Domain, Product, Source, CommandSHA, Version, Target string
}

func fixedUnslopToolchainPurpose() unslopToolchainPurpose {
	command, _ := json.Marshal(unslopCaptureCommand())
	return unslopToolchainPurpose{
		Domain: "godd-unslop-toolchain-input-v1", Product: "godd-unslop",
		Source: unslopCaptureSource, CommandSHA: digest(command),
		Version: rustToolchainVersion, Target: rustToolchainHost,
	}
}

// Keep the Rust binding from #729 separate from the captured toolchain hash.
// It covers the two executables, their origin and alias metadata. The
// supervisor also needs a separately held Windows link input set.
// A digest is a comparison value, never permission to construct a provider.
type unslopRustToolchainBinding struct{ SHA string }
type unslopRustToolchainBoundFile struct {
	InstallPath        string           `json:"install_path"`
	PhysicalPath       string           `json:"physical_path"`
	Identity           softwareIdentity `json:"identity"`
	ViaInstallIdentity softwareIdentity `json:"via_install_identity"`
	ACLSHA             string           `json:"acl_sha256"`
	SHA                string           `json:"sha256"`
	Bytes              int              `json:"bytes"`
}
type unslopRustToolchainBindingRecord struct {
	Domain  string                          `json:"domain"`
	Purpose unslopToolchainPurpose          `json:"purpose"`
	Origin  rustToolchainOrigin             `json:"origin"`
	Alias   rustToolchainAlias              `json:"alias"`
	Files   [2]unslopRustToolchainBoundFile `json:"files"`
}

func bindUnslopRustToolchain(purpose unslopToolchainPurpose, held rustToolchainHeld, roots rustToolchainRoots) (unslopRustToolchainBinding, bool) {
	if purpose != fixedUnslopToolchainPurpose() || !rustToolchainInputsMatch(held, roots) {
		return unslopRustToolchainBinding{}, false
	}
	record := unslopRustToolchainBindingRecord{Domain: "godd-unslop-rust-toolchain-binding-v1", Purpose: purpose, Origin: held.Origin, Alias: held.Alias}
	for i, file := range [2]rustToolchainHeldFile{held.Cargo, held.Rustc} {
		record.Files[i] = unslopRustToolchainBoundFile{InstallPath: file.InstallPath, PhysicalPath: file.PhysicalPath, Identity: file.Identity, ViaInstallIdentity: file.ViaInstallIdentity, ACLSHA: file.ACLSHA, SHA: digest(file.Raw), Bytes: len(file.Raw)}
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return unslopRustToolchainBinding{}, false
	}
	defer clear(raw)
	return unslopRustToolchainBinding{SHA: digest(raw)}, true
}

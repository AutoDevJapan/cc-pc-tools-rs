package main

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

const archiveName = "windows-capacity-artifact.zip"

var sha256Hex = regexp.MustCompile("^[0-9a-f]{64}$")

func verifyArchive(root *os.Root, archiveSHA, manifestSHA string) error {
	f, err := root.Open(archiveName)
	if err != nil {
		return err
	}
	defer f.Close()
	return verifyArchiveFile(f, archiveSHA, manifestSHA)
}

func verifyArchiveFile(f *os.File, archiveSHA, manifestSHA string) error {
	if !sha256Hex.MatchString(archiveSHA) || !sha256Hex.MatchString(manifestSHA) {
		return errors.New("missing archive or manifest SHA-256")
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("artifact download is not a regular file")
	}
	hash := sha256.New()
	n, err := io.Copy(hash, f)
	if err != nil {
		return err
	}
	if n != info.Size() || fmt.Sprintf("%x", hash.Sum(nil)) != archiveSHA {
		return errors.New("archive digest mismatch")
	}
	archive, err := zip.NewReader(f, n)
	if err != nil {
		return err
	}
	if len(archive.File) != len(fixtureFiles)+1 {
		return errors.New("artifact must contain exactly three files")
	}
	entries := make(map[string]*zip.File, len(archive.File))
	for _, entry := range archive.File {
		if entries[entry.Name] != nil || !entry.Mode().IsRegular() {
			return errors.New("artifact has a duplicate or non-regular member")
		}
		entries[entry.Name] = entry
	}
	m, err := readArchiveManifest(entries[manifestName], manifestSHA)
	if err != nil {
		return err
	}
	if m.Schema != 1 || len(m.Files) != len(fixtureFiles) {
		return errors.New("invalid artifact manifest inventory")
	}
	for i, input := range fixtureFiles {
		file := m.Files[i]
		entry := entries[input.path]
		if entry == nil || file.Name != filepath.Base(input.path) ||
			file.Bytes <= 0 || entry.UncompressedSize64 != uint64(file.Bytes) ||
			!sha256Hex.MatchString(file.SHA256) {
			return fmt.Errorf("artifact member %s does not match manifest", input.path)
		}
		r, err := entry.Open()
		if err != nil {
			return err
		}
		hash.Reset()
		size, readErr := io.Copy(hash, io.LimitReader(r, file.Bytes+1))
		if err := errors.Join(readErr, r.Close()); err != nil {
			return err
		}
		if size != file.Bytes || fmt.Sprintf("%x", hash.Sum(nil)) != file.SHA256 {
			return fmt.Errorf("artifact member %s does not match manifest", input.path)
		}
	}
	after, err := f.Stat()
	if err != nil {
		return err
	}
	if after.Size() != n || !after.ModTime().Equal(info.ModTime()) {
		return errors.New("artifact archive changed during verification")
	}
	return nil
}

func readArchiveManifest(entry *zip.File, want string) (manifest, error) {
	const maxManifestBytes = 16 << 10
	if entry == nil || entry.UncompressedSize64 > maxManifestBytes {
		return manifest{}, errors.New("artifact manifest is missing or too large")
	}
	r, err := entry.Open()
	if err != nil {
		return manifest{}, err
	}
	data, readErr := io.ReadAll(io.LimitReader(r, maxManifestBytes+1))
	if err := errors.Join(readErr, r.Close()); err != nil {
		return manifest{}, err
	}
	if len(data) > maxManifestBytes || fmt.Sprintf("%x", sha256.Sum256(data)) != want {
		return manifest{}, errors.New("manifest digest mismatch")
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return manifest{}, err
	}
	return m, nil
}

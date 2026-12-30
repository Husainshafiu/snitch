package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
)

// Not ./..., which would include a Go SDK kept in bin/sdk.
var packages = []string{".", "./internal/...", "./packaging/..."}

var noticeFiles = []string{"LICENSE", "NOTICE", "THIRD_PARTY_NOTICES.txt"}

// The version ends up in linker flags, so keep it to plain characters.
var versionPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

func main() {
	version := "dev"
	if len(os.Args) > 1 {
		version = os.Args[1]
	}
	if len(os.Args) > 2 || version != "dev" && !versionPattern.MatchString(version) {
		fmt.Fprintln(os.Stderr, "Usage: go run -mod=readonly ./packaging/release [vMAJOR.MINOR.PATCH]")
		os.Exit(2)
	}
	if err := release(version); err != nil {
		fmt.Fprintln(os.Stderr, "VM Watcher release:", err)
		os.Exit(1)
	}
}

func release(version string) error {
	installer, err := os.ReadFile(filepath.Join("packaging", "install-linux.sh"))
	if err != nil {
		return err
	}
	// Windows Git checkouts may use CRLF, but the installer runs on Linux.
	installer = bytes.ReplaceAll(installer, []byte("\r\n"), []byte("\n"))

	// The licenses of the bundled libraries require their notices in every download.
	notices := map[string][]byte{}
	for _, name := range noticeFiles {
		if notices[name], err = os.ReadFile(name); err != nil {
			return err
		}
	}

	fmt.Println("Testing VM Watcher")
	if err := runGo(runtime.GOOS, runtime.GOARCH, "test", append([]string{"-count=1"}, packages...)...); err != nil {
		return err
	}
	fmt.Println("Vetting VM Watcher")
	if err := runGo(runtime.GOOS, runtime.GOARCH, "vet", packages...); err != nil {
		return err
	}

	if err := os.MkdirAll("bin", 0755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp("bin", ".releases-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)

	targets := []struct{ os, arch string }{
		{"linux", "amd64"},
		{"linux", "arm64"},
		{"windows", "amd64"},
		{"darwin", "arm64"},
		{"darwin", "amd64"},
	}
	var artifacts []string
	for _, target := range targets {
		name := "vmwatcher-" + target.os + "-" + target.arch
		if target.os == "windows" {
			name += ".exe"
		}
		binary := filepath.Join(stage, name)
		fmt.Println("Building", name)
		if err := runGo(target.os, target.arch, "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w -X main.version="+version, "-o", binary, "."); err != nil {
			return err
		}
		artifacts = append(artifacts, name)
		// Each archive carries the notices. A tar file also keeps the program
		// executable, which a plain download does not.
		archive := strings.TrimSuffix(name, ".exe") + ".tar.gz"
		if target.os == "windows" {
			archive = strings.TrimSuffix(name, ".exe") + ".zip"
			err = writeZip(filepath.Join(stage, archive), binary, notices)
		} else if target.os == "linux" {
			err = writeTar(filepath.Join(stage, archive), binary, installer, notices)
		} else {
			err = writeTar(filepath.Join(stage, archive), binary, nil, notices)
		}
		if err != nil {
			return err
		}
		artifacts = append(artifacts, archive)
	}

	for _, name := range noticeFiles {
		if err := os.WriteFile(filepath.Join(stage, name), notices[name], 0644); err != nil {
			return err
		}
		artifacts = append(artifacts, name)
	}

	if err := writeChecksums(stage, artifacts); err != nil {
		return err
	}
	output := filepath.Join("bin", "releases")
	if err := replaceRelease(stage, output); err != nil {
		return err
	}
	fmt.Println("Release artifacts written to", output)
	return nil
}

func replaceRelease(stage, output string) error {
	previous := stage + "-previous"
	if err := os.Rename(output, previous); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return os.Rename(stage, output)
		}
		return err
	}
	if err := os.Rename(stage, output); err != nil {
		return errors.Join(err, os.Rename(previous, output))
	}
	return os.RemoveAll(previous)
}

func runGo(goos, goarch, command string, args ...string) error {
	cmd := exec.Command("go", append([]string{command, "-mod=readonly"}, args...)...)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+goarch)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go %s (%s/%s): %w", command, goos, goarch, err)
	}
	return nil
}

func writeZip(path, binary string, notices map[string][]byte) (err error) {
	program, err := os.ReadFile(binary)
	if err != nil {
		return err
	}
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	archive := zip.NewWriter(file)
	defer func() { err = errors.Join(err, archive.Close()) }()
	add := func(name string, data []byte) error {
		entry, err := archive.Create(name)
		if err != nil {
			return err
		}
		_, err = entry.Write(data)
		return err
	}
	if err := add("vmwatcher.exe", program); err != nil {
		return err
	}
	for _, name := range noticeFiles {
		if err := add(name, notices[name]); err != nil {
			return err
		}
	}
	return nil
}

// writeTar includes the installer unless it is nil.
func writeTar(path, binary string, installer []byte, notices map[string][]byte) (err error) {
	executable, err := os.Open(binary)
	if err != nil {
		return err
	}
	defer executable.Close()
	info, err := executable.Stat()
	if err != nil {
		return err
	}

	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	compressed := gzip.NewWriter(file)
	defer func() { err = errors.Join(err, compressed.Close()) }()
	archive := tar.NewWriter(compressed)
	defer func() { err = errors.Join(err, archive.Close()) }()

	if err := writeFile(archive, "vmwatcher", 0755, executable, info.Size()); err != nil {
		return err
	}
	for _, name := range noticeFiles {
		if err := writeFile(archive, name, 0644, bytes.NewReader(notices[name]), int64(len(notices[name]))); err != nil {
			return err
		}
	}
	if installer == nil {
		return nil
	}
	return writeFile(archive, "install-linux.sh", 0755, bytes.NewReader(installer), int64(len(installer)))
}

func writeFile(archive *tar.Writer, name string, mode int64, data io.Reader, size int64) error {
	if err := archive.WriteHeader(&tar.Header{
		Name: name, Mode: mode, Size: size, Typeflag: tar.TypeReg, Format: tar.FormatUSTAR,
	}); err != nil {
		return err
	}
	_, err := io.Copy(archive, data)
	return err
}

func writeChecksums(dir string, artifacts []string) error {
	sort.Strings(artifacts)
	var manifest bytes.Buffer
	for _, name := range artifacts {
		file, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		digest := sha256.New()
		_, err = io.Copy(digest, file)
		if err := errors.Join(err, file.Close()); err != nil {
			return err
		}
		fmt.Fprintf(&manifest, "%x  %s\n", digest.Sum(nil), name)
	}
	return os.WriteFile(filepath.Join(dir, "SHA256SUMS"), manifest.Bytes(), 0644)
}

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	hostPattern  = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?(:[0-9]{1,5})?$`)
	tokenPattern = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

// readToken takes an existing token from standard input, which
// keeps it out of the process list.
func readToken(input io.Reader) (string, error) {
	raw, err := io.ReadAll(io.LimitReader(input, 256))
	if err != nil {
		return "", err
	}
	// PowerShell can add a byte order mark and always ends the line.
	token := strings.TrimSpace(strings.TrimPrefix(string(raw), "\uFEFF"))
	if !tokenPattern.MatchString(token) {
		return "", errors.New("expected the 64-character token on standard input")
	}
	return token, nil
}

// cappedLog keeps a service log below its limit by starting over when full.
// Reconnect attempts would otherwise grow it forever.
type cappedLog struct {
	mu    sync.Mutex
	file  *os.File
	size  int64
	limit int64
}

func openLog(path string, limit int64) (*cappedLog, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	size, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return &cappedLog{file: file, size: size, limit: limit}, nil
}

func (l *cappedLog) Write(line []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.size+int64(len(line)) > l.limit {
		if err := l.file.Truncate(0); err != nil {
			return 0, err
		}
		if _, err := l.file.Seek(0, io.SeekStart); err != nil {
			return 0, err
		}
		l.size = 0
	}
	n, err := l.file.Write(line)
	l.size += int64(n)
	return n, err
}

var (
	programFiles = []string{"vmwatcher.exe"}
	dataFiles    = []string{"agent.token", "cloudflare.token", "agent.log", "samples.db", "samples.db-journal",
		"samples.db.corrupt", "samples.db.corrupt-journal"}
)

// removeOwned deletes the named files and then their directory. It keeps a
// directory that holds anything else, since that is not this program's to delete.
func removeOwned(dir string, names []string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory, so it was kept", dir)
	}
	for _, name := range names {
		if err := removeFile(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return fmt.Errorf("%s holds other files, so it was kept", dir)
	}
	return removeFile(dir)
}

// removeFile retries for a few seconds, because antivirus software can hold a
// file open on Windows.
func removeFile(path string) error {
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(250 * time.Millisecond) {
		err := os.Remove(path)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
	}
}

// readAccessFile rejects a wrongly chosen large file before copying it.
func readAccessFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	const limit = 4096
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err == nil && len(raw) > limit {
		err = errors.New("the Cloudflare credential file is too large")
	}
	return raw, err
}

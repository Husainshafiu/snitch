package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadToken(t *testing.T) {
	token := strings.Repeat("0a", 32)
	for _, input := range []string{token, token + "\n", token + "\r\n", "\uFEFF" + token + "\r\n"} {
		if got, err := readToken(strings.NewReader(input)); err != nil || got != token {
			t.Errorf("%q: got %q, %v", input, got, err)
		}
	}
	for _, input := range []string{"", token[1:], token + "0", token + "\n" + token, strings.Repeat("z", 64)} {
		if _, err := readToken(strings.NewReader(input)); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
}

func TestHostPattern(t *testing.T) {
	for _, host := range []string{"watcher.example.com", "watcher.example.com:7218", "10.0.0.4", "a"} {
		if !hostPattern.MatchString(host) {
			t.Errorf("rejected %q", host)
		}
	}
	for _, host := range []string{"", "https://watcher.example.com", "watcher.example.com/path", "a b", "-a.com", "a.com:", "a.com:7218:1", `a" -x`} {
		if hostPattern.MatchString(host) {
			t.Errorf("accepted %q", host)
		}
	}
}

func TestCappedLogStartsOver(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.log")
	for range 2 { // The second round reopens an existing file.
		output, err := openLog(path, 20)
		if err != nil {
			t.Fatal(err)
		}
		for range 5 {
			if n, err := output.Write([]byte("12345678\n")); n != 9 || err != nil {
				t.Fatal(n, err)
			}
		}
		if err := output.file.Close(); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil || len(raw) > 20 || !strings.HasSuffix(string(raw), "12345678\n") || strings.Contains(string(raw), "\x00") {
			t.Fatalf("got %q, %v", raw, err)
		}
	}
}

func TestRemoveOwnedKeepsOtherFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "vmwatcher")
	write := func(names ...string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	write("agent.token", "samples.db", "someone-elses.txt")
	if err := removeOwned(dir, dataFiles); err == nil {
		t.Fatal("did not report the other file")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "someone-elses.txt" {
		t.Fatalf("%v, %v", entries, err)
	}
	if err := os.Remove(filepath.Join(dir, "someone-elses.txt")); err != nil {
		t.Fatal(err)
	}
	write(dataFiles...)
	for range 2 { // The second time there is nothing left.
		if err := removeOwned(dir, dataFiles); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal("directory remains")
		}
	}
}

func TestReadAccessFileIsBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access")
	for size, ok := range map[int]bool{4096: true, 4097: false} {
		if err := os.WriteFile(path, make([]byte, size), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readAccessFile(path); (err == nil) != ok {
			t.Errorf("%d bytes: %v", size, err)
		}
	}
}

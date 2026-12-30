//go:build linux || darwin

package link

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestNamedPipeIsRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := unix.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := New("wss://host", path); err == nil {
		t.Fatal("accepted a named pipe")
	}
}

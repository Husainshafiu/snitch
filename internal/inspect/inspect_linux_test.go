package inspect

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/shirou/gopsutil/v4/common"
)

func TestProcessesUsesConfiguredProcRoot(t *testing.T) {
	pid := os.Getpid()
	root := t.TempDir()
	pidDir := filepath.Join(root, strconv.Itoa(pid))
	if err := os.Mkdir(pidDir, 0700); err != nil {
		t.Fatal(err)
	}
	for file, contents := range map[string]string{
		"comm":  "kernel-name\n",
		"statm": "8 3 0 0 0 0 0\n",
	} {
		if err := os.WriteFile(filepath.Join(pidDir, file), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}

	want := Process{PID: int32(pid), Name: "kernel-name", RSSBytes: uint64(3 * os.Getpagesize())}
	assertProcesses := func(t *testing.T, ctx context.Context) {
		t.Helper()
		rows, err := Processes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0] != want {
			t.Fatalf("got %+v, want %+v", rows, want)
		}
	}
	t.Run("environment", func(t *testing.T) {
		t.Setenv("HOST_PROC", root)
		assertProcesses(t, t.Context())
	})
	t.Run("context overrides environment", func(t *testing.T) {
		t.Setenv("HOST_PROC", t.TempDir())
		ctx := context.WithValue(t.Context(), common.EnvKey, common.EnvMap{common.HostProcEnvKey: root})
		assertProcesses(t, ctx)
	})
}

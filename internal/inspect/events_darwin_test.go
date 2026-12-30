package inspect

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOnlyRealCrashesAreReported(t *testing.T) {
	dir := t.TempDir()
	for name, contents := range map[string]string{
		"app-2026-12-29-100000.ips":              `{"bug_type":"309"}`,
		"panicky-2026-12-29-100000.ips":          `{"bug_type":"309"}`,
		"panic-full-2026-12-29-100000.ips":       `{"bug_type":"210"}`,
		"JetsamEvent-2026-12-29-100000.ips":      `{"bug_type":"298"}`,
		"ExcUserFault_app-2026-12-29-100000.ips": `{"bug_type":"309"}`,
		"stacks-2026-12-29-100000.ips":           `{"bug_type":"288"}`,
		"app-2026-12-29-100000.diag":             "",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents+"\n{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]string{}
	for _, event := range crashEvents(t.Context(), dir, time.Now().Add(-time.Hour)).Incidents {
		got[event.Message] = event.Kind
	}
	if len(got) != 4 || got["app crashed"] != kindCrash || got["panicky crashed"] != kindCrash || got["Kernel panic"] != kindCrash || got["Memory pressure: macOS ended processes"] != kindOOM {
		t.Fatal(got)
	}
}

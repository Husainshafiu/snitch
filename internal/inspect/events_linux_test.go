package inspect

import (
	"os"
	"path/filepath"
	"testing"
)

func TestJournalIncidents(t *testing.T) {
	const output = `{"__REALTIME_TIMESTAMP":"1798000000000000","PRIORITY":"3","_TRANSPORT":"kernel","MESSAGE":"Out of memory: Killed process 812 (dotnet) total-vm:1kB"}
{"__REALTIME_TIMESTAMP":"1798000000000000","PRIORITY":"6","_TRANSPORT":"kernel","MESSAGE":"nginx[42]: segfault at 0 ip 0 sp 0 error 4 in nginx"}
{"__REALTIME_TIMESTAMP":"1798000000000000","PRIORITY":"3","_TRANSPORT":"kernel","MESSAGE":"blk_update_request: I/O error, dev sda, sector 1"}
{"__REALTIME_TIMESTAMP":"1798000000000000","PRIORITY":"4","MESSAGE_ID":"d9b373ed55a64feb8242e02dbe79a49c","_UID":"0","UNIT":"web.service","_SYSTEMD_UNIT":"init.scope","MESSAGE":"web.service: Failed with result 'exit-code'."}
{"__REALTIME_TIMESTAMP":"1798000000000000","PRIORITY":"2","MESSAGE_ID":"fc2e22bc6ee647b6b90729ab34a250b1","_UID":"990","_SYSTEMD_UNIT":"systemd-coredump@1-2-3.service","COREDUMP_COMM":"api","COREDUMP_UNIT":"api.service","COREDUMP_SIGNAL_NAME":"SIGSEGV","MESSAGE":"stack"}
{"__REALTIME_TIMESTAMP":"1798000000000000","PRIORITY":"4","_TRANSPORT":"driver","SYSLOG_IDENTIFIER":"systemd-journald","MESSAGE":"File /var/log/journal/x/system.journal corrupted or uncleanly shut down, renaming and replacing."}
{"__REALTIME_TIMESTAMP":"1798000000000000","PRIORITY":"4","_TRANSPORT":"driver","SYSLOG_IDENTIFIER":"systemd-journald","MESSAGE":"File /var/log/journal/x/user-1000.journal corrupted or uncleanly shut down, renaming and replacing."}
{"__REALTIME_TIMESTAMP":"1798000000000000","PRIORITY":"6","_TRANSPORT":"kernel","MESSAGE":"docker0: port 1 entered blocking state"}
not json
{"__REALTIME_TIMESTAMP":"1798000000000000","PRIORITY":["3","4"],"SYSLOG_IDENTIFIER":"app","MESSAGE":[104,105,255]}
`
	entries := parseJournal(output)
	if len(entries) != 9 {
		t.Fatalf("%d entries", len(entries))
	}
	want := []string{"oom:kernel", "crash:kernel", "disk:kernel", "service:web.service", "crash:api.service", "power:system"}
	var got []Event
	for _, entry := range entries {
		if event, ok := entry.incident(); ok {
			got = append(got, event)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i, event := range got {
		if event.Kind+":"+event.Source != want[i] {
			t.Errorf("%d: %+v", i, event)
		}
	}
	if got[0].Message != "Out of memory: the kernel killed dotnet" || got[4].Message != "api crashed (SIGSEGV)" {
		t.Error(got[0].Message, got[4].Message)
	}
	if last := entries[8].log(); last.Severity != "error" || last.Message != "hi\xff" {
		t.Errorf("%+v", last)
	}
}

func TestJournalReadable(t *testing.T) {
	root := t.TempDir()
	if !journalReadable(root, filepath.Join(root, "missing")) {
		t.Error("an absent journal is not a permission problem")
	}
	if os.Geteuid() == 0 {
		t.Skip("root can read everything")
	}
	if err := os.MkdirAll(filepath.Join(root, "id"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "id"), 0); err != nil {
		t.Fatal(err)
	}
	if journalReadable(root) {
		t.Error("missed a blocked journal directory")
	}
	if err := os.Chmod(filepath.Join(root, "id"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "id", "system.journal"), nil, 0); err != nil {
		t.Fatal(err)
	}
	if journalReadable(root) {
		t.Error("missed an unreadable journal")
	}
}

func TestUsersCannotForgeIncidents(t *testing.T) {
	const output = `{"__REALTIME_TIMESTAMP":"1798000000000000","_UID":"1000","_TRANSPORT":"journal","MESSAGE_ID":"fe6faa94e7774663a0da52717891d8ef","UNIT":"ssh.service","MESSAGE":"x"}
{"__REALTIME_TIMESTAMP":"1798000000000000","_UID":"1000","_TRANSPORT":"syslog","SYSLOG_IDENTIFIER":"systemd-journald","MESSAGE":"File /var/log/journal/x/system.journal corrupted or uncleanly shut down"}
`
	for _, entry := range parseJournal(output) {
		if event, ok := entry.incident(); ok {
			t.Errorf("accepted %+v", event)
		}
	}
}

func TestLongAndUnusualJournalMessages(t *testing.T) {
	entries := parseJournal(`{"__REALTIME_TIMESTAMP":"1798000000000000","PRIORITY":"3","MESSAGE":null}
{"__REALTIME_TIMESTAMP":"1798000000000000","PRIORITY":"3","_TRANSPORT":"kernel","MESSAGE":"Out of memory (oom_kill_allocating_task): Killed process 7 (java) total-vm:1kB"}
{"__REALTIME_TIMESTAMP":"17980000`)
	if len(entries) != 2 || entries[0].log().Message == "" {
		t.Fatalf("%+v", entries)
	}
	if event, ok := entries[1].incident(); !ok || event.Kind != kindOOM {
		t.Fatalf("%+v", event)
	}
}

func TestCountCPUs(t *testing.T) {
	if n := countCPUs("cpu  1 2 3\ncpu0 1 2\ncpu1 1 2\ncpu12 1 2\nintr 5\n"); n != 3 {
		t.Fatal(n)
	}
}

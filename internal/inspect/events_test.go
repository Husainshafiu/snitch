package inspect

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func TestFoldMergesRepeatsAndKeepsNewest(t *testing.T) {
	start := time.Unix(1000, 0).UTC()
	var rows []Event
	for i := range 50 {
		rows = append(rows, Event{At: start.Add(time.Duration(i) * time.Second), Kind: kindLog, Source: "sshd", Message: fmt.Sprintf("error from pid %d", i)})
	}
	rows = append(rows, Event{At: start.Add(-time.Hour), Kind: kindLog, Source: "nginx", Message: "bind failed"})
	got := fold(rows)
	if len(got) != 2 || got[0].Count != 50 || got[0].At != start.Add(49*time.Second) || *got[0].FirstAt != start || got[1].Source != "nginx" || got[1].Count != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestRedact(t *testing.T) {
	for _, message := range []string{
		"login password=hunter2secret failed",
		`{"apiKey": "hunter2secret"}`,
		"Authorization: Bearer hunter2secret",
		"postgres://app:hunter2secret@db/main",
		"DB_PASSWORD='hunter2secret'",
		"Server=db;Password=hunter2secret;Port=1",
		"token: hunter2secret",
		"mysqld --password hunter2secret --port 1",
		"Authorization: token hunter2secret",
		"Authorization: hunter2secret",
		"clone https://hunter2secret@github.com/repo",
		"tool --api_key hunter2secret",
		`{"password":"a\"hunter2secret"}`,
		`body="{\"token\":\"hunter2secret\"}"`,
		"sent Bearer hunter2secret",
		`"authorization":"Digest hunter2secret"`,
		"password => 'hunter2secret'",
		`{"token":null,"password":"my hunter2secret"}`,
		`{"url":"https://h/x","password":"my@pass hunter2secret"}`,
		`Server=db;Password="a;b hunter2secret";Port=1`,
		`Server=db;Password="a""b hunter2secret";Port=1`,
		`Server=db;Password='a;b hunter2secret';Port=1`,
		"curl -u 'bob:my hunter2secret' https://example.com",
		"password := hunter2secret",
		"password == hunter2secret",
		"postgres://app:p@hunter2secret@db/main",
		"https://app:pa/hunter2secret@db/main",
		"Password=ab;hunter2secret",
		"password=p&hunter2secret",
		"Server=db;Password=two hunter2secret;Port=1",
		`password="never closed hunter2secret`,
		`{\"password\":\"two hunter2secret\"}`,
		`Authorization: Digest username="bob", response="hunter2secret"`,
		"token=Bearer hunter2secret",
		"DB_PASS=hunter2secret",
		"pass: hunter2secret",
		"passphrase=hunter2secret",
		"AccountKey=hunter2secret==",
		"Cookie: a=1; session=hunter2secret",
		"curl -u bob:hunter2secret https://example.com",
		"got eyJhbGciOiJI.hunter2secret.c2ln",
		"-----BEGIN RSA PRIVATE KEY-----\nhunter2secret\n-----END RSA PRIVATE KEY-----",
		"-----BEGIN PRIVATE KEY-----\nhunter2secret",
	} {
		if got := redact(message); strings.Contains(got, "hunter2") {
			t.Errorf("leaked: %s", got)
		}
	}
	for _, plain := range []string{"nginx.service: Failed with result 'exit-code'.", "Basic authentication failed for bob", "access-token expired yesterday", "bypass: enabled", "see https://example.com/a?b=c for help",
		"mkdir -p /var/lib/app"} {
		if got := redact(plain); got != plain {
			t.Errorf("changed plain text: %s", got)
		}
	}
}

func TestMeasureCPU(t *testing.T) {
	before := []Process{{PID: 1, Name: "a", hasCPU: true}, {PID: 2, Name: "old", hasCPU: true}, {PID: 3, Name: "c", hasCPU: true, cpuTime: time.Second}}
	after := []Process{{PID: 1, Name: "a", hasCPU: true, cpuTime: time.Second}, {PID: 2, Name: "new", hasCPU: true, cpuTime: time.Second},
		{PID: 3, Name: "c", hasCPU: true}, {PID: 4, Name: "d", hasCPU: true, cpuTime: time.Second}}
	measureCPU(before, after, time.Second, 4)
	if after[0].CPUPercent == nil || *after[0].CPUPercent != 25 {
		t.Fatal("wrong share of machine CPU")
	}
	for _, p := range after[1:] {
		if p.CPUPercent != nil {
			t.Errorf("PID %d has an invented reading", p.PID)
		}
	}
}

func TestFitKeepsImportantRows(t *testing.T) {
	report := Report{Kind: "services"}
	for i := range 1000 {
		report.Services = append(report.Services, Service{Name: fmt.Sprintf("%d%s", i, strings.Repeat("x", 500)), State: "active"})
	}
	report.Services[0].State = "failed"
	payload, err := fit(report)
	if err != nil {
		t.Fatal(err)
	}
	var got Report
	if err := json.Unmarshal(payload, &got); err != nil {
		t.Fatal(err)
	}
	if len(payload) > MaxReport || len(got.Services) < 100 || got.Services[0].State != "failed" {
		t.Fatalf("%d bytes, %d services", len(payload), len(got.Services))
	}
}

func TestEncodeRejectsUnknownKind(t *testing.T) {
	if _, err := Encode(t.Context(), "shell"); err == nil {
		t.Fatal("accepted an unknown inspection")
	}
}

func TestWindowsEvents(t *testing.T) {
	event := func(provider string, id, level int, message string) string {
		return fmt.Sprintf(`<Event xmlns='http://schemas.microsoft.com/win/2004/08/events/event'><System><Provider Name='%s'/><EventID Qualifiers='0'>%d</EventID><Level>%d</Level><TimeCreated SystemTime='2026-12-29T10:00:00.1234567Z'/></System><EventData><Data Name='x'>raw data</Data></EventData><RenderingInfo Culture='en-US'><Message>%s</Message></RenderingInfo></Event>`, provider, id, level, message)
	}
	text := event("Microsoft-Windows-Kernel-Power", 41, 1, "rebooted") + "\r\n" +
		event("Service Control Manager", 7031, 2, "The Web service terminated unexpectedly") +
		event("Some Vendor", 1000, 4, "unrelated") + event("Application Error", 1000, 2, "")
	// Characters XML forbids must not hide the events after them.
	if rows, complete := parseWindowsEvents(event("a", 1, 2, "bad \x01 text") + event("b", 2, 2, "next")); len(rows) != 2 || !complete {
		t.Fatal("lost events after a control character")
	}
	if rows, complete := parseWindowsEvents(event("a", 1, 2, "ok") + "<Event><broken"); len(rows) != 1 || complete {
		t.Fatal("damaged output reported as complete")
	}
	broken := strings.Replace(event("a", 1, 2, "x"), "2026-12-29T10", "bad", 1)
	if rows, complete := parseWindowsEvents(broken); len(rows) != 0 || complete {
		t.Fatal("undated event reported as complete")
	}
	units := utf16.Encode([]rune(text))
	raw := []byte{0xff, 0xfe}
	for _, u := range units {
		raw = append(raw, byte(u), byte(u>>8))
	}
	for name, output := range map[string]string{"utf8": text, "utf16": string(raw), "utf16 without BOM": string(raw[2:])} {
		rows, complete := parseWindowsEvents(output)
		if len(rows) != 4 || !complete {
			t.Fatalf("%s: %d events", name, len(rows))
		}
		var kinds []string
		for _, row := range rows {
			if incident, ok := row.incident(); ok {
				kinds = append(kinds, incident.Kind)
			}
		}
		if strings.Join(kinds, ",") != "power,service,crash" || rows[3].log().Message != "raw data" || rows[1].log().Severity != "error" {
			t.Fatalf("%s: %v", name, kinds)
		}
	}
}

func TestTrimmedEventsSaySo(t *testing.T) {
	var events Events
	for range 1000 {
		events.Logs = append(events.Logs, Event{Kind: kindLog, Message: strings.Repeat("x", 400)})
	}
	payload, err := fit(Report{Kind: "events", Events: &events})
	if err != nil || len(payload) > MaxReport || !strings.Contains(string(payload), noteTruncated) {
		t.Fatalf("%d bytes, %v", len(payload), err)
	}
}

func TestFoldKeepsDevicesApart(t *testing.T) {
	message := func(device string, sector int) Event {
		return Event{Kind: kindDisk, Source: "kernel", Message: fmt.Sprintf("I/O error, dev %s, sector %d", device, sector)}
	}
	devices := []string{"sda1", "sdb1", "nvme0n1", "nvme1n1", "dm-0", "dm-1"}
	var rows []Event
	for _, device := range devices {
		rows = append(rows, message(device, 100), message(device, 2048))
	}
	if got := fold(rows); len(got) != len(devices) || got[0].Count != 2 {
		t.Fatalf("%+v", got)
	}
}

func TestFoldRedactsSources(t *testing.T) {
	if got := fold([]Event{{Source: "app --token hunter2secret"}}); strings.Contains(got[0].Source, "hunter2") {
		t.Fatal(got[0].Source)
	}
}

func TestSteadyBoot(t *testing.T) {
	start := time.Unix(1_700_000_000, 0)
	first := *steadyBoot(start)
	if got := *steadyBoot(start.Add(time.Second)); got != first {
		t.Fatal(got)
	}
	if got := *steadyBoot(start.Add(time.Hour)); got != first.Add(time.Hour) {
		t.Fatal(got)
	}
}

func TestWindowsName(t *testing.T) {
	for _, c := range []struct {
		name  string
		build uint32
		want  string
	}{{"Windows 10 Pro", 26100, "Windows 11 Pro"}, {"Windows 10 Pro", 19045, "Windows 10 Pro"}, {"Windows Server 2025 Standard", 26100, "Windows Server 2025 Standard"}} {
		if got := windowsName(c.name, c.build); got != c.want {
			t.Error(got)
		}
	}
}

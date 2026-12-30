package inspect

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Stable systemd catalog IDs. See systemd's sd-messages.h.
const (
	idCoredump     = "fc2e22bc6ee647b6b90729ab34a250b1"
	idUnitFailed   = "d9b373ed55a64feb8242e02dbe79a49c"
	idUnitOOM      = "fe6faa94e7774663a0da52717891d8ef"
	idBootFinished = "b07a249cd024414a82dd00cd181378ff"
)

func systemEvents(ctx context.Context) Events {
	var result Events
	path := "/usr/bin/journalctl"
	if _, err := os.Stat(path); err != nil {
		path = "/bin/journalctl"
		if _, err := os.Stat(path); err != nil {
			result.note("This VM has no systemd journal, so crashes and system logs are unavailable.")
			return result
		}
	}
	if !journalReadable("/var/log/journal", "/run/log/journal") {
		result.note("The agent cannot read the system journal. Add it to the systemd-journal group and restart it.")
	}
	if _, err := os.Stat("/var/log/journal"); err != nil {
		result.note("This VM keeps its log in memory only, so history starts at the last boot.")
	}
	query := func(limit int, args ...string) []journalEntry {
		output, err := managerOutput(ctx, path, append([]string{"--quiet", "--no-pager", "--reverse", "--output=json",
			"--output-fields=MESSAGE,MESSAGE_ID,PRIORITY,UNIT,_SYSTEMD_UNIT,SYSLOG_IDENTIFIER,_TRANSPORT,_UID,COREDUMP_COMM,COREDUMP_UNIT,COREDUMP_SIGNAL_NAME",
			"--lines=" + strconv.Itoa(limit)}, args...)...)
		tooLarge := errors.Is(err, errTooLarge)
		if err != nil && !tooLarge {
			result.note("Some of the system journal could not be read.")
			return nil
		}
		entries := parseJournal(output)
		// Newest first, so output cut at the limit still has the latest entries.
		if tooLarge || len(entries) >= limit {
			result.note(noteTruncated)
		}
		return entries
	}
	// Separate bounded queries keep a noisy error source from pushing crashes out.
	var entries []journalEntry
	for _, id := range []string{idCoredump, idUnitFailed, idUnitOOM, idBootFinished} {
		entries = append(entries, query(200, "--since=-7d", "MESSAGE_ID="+id)...)
	}
	entries = append(entries, query(300, "--since=-7d", "--priority=0..3", "_TRANSPORT=kernel")...)
	entries = append(entries, query(5000, "--since=-7d", "--priority=6..6", "_TRANSPORT=kernel")...)
	entries = append(entries, query(200, "--since=-7d", "--priority=4..4", "SYSLOG_IDENTIFIER=systemd-journald")...)
	for _, entry := range entries {
		if event, ok := entry.incident(); ok {
			result.Incidents = append(result.Incidents, event)
		}
	}
	for _, entry := range query(1000, "--since=-24h", "--priority=0..3") {
		result.Logs = append(result.Logs, entry.log())
	}
	return result
}

// journalReadable reports false only when journal files exist and none opens.
func journalReadable(roots ...string) bool {
	found := false
	for _, root := range roots {
		if _, err := os.Stat(root); err != nil {
			continue
		}
		machines, err := os.ReadDir(root)
		if err != nil {
			found = true
			continue
		}
		for _, machine := range machines {
			f, err := os.Open(filepath.Join(root, machine.Name(), "system.journal"))
			if err == nil {
				f.Close()
				return true
			}
			// A blocked directory hides whether the file exists.
			found = found || !os.IsNotExist(err)
		}
	}
	return !found
}

type journalEntry struct {
	at     time.Time
	fields map[string]string
}

func parseJournal(output string) []journalEntry {
	var entries []journalEntry
	for line := range strings.Lines(output) {
		var raw map[string]json.RawMessage
		if json.Unmarshal([]byte(line), &raw) != nil {
			continue
		}
		fields := make(map[string]string, len(raw))
		for name, value := range raw {
			fields[name] = journalText(value)
			// journalctl leaves out values over 4 KiB.
			if name == "MESSAGE" && string(value) == "null" {
				fields[name] = "(This message is too long to show. See journalctl on the VM.)"
			}
		}
		micros, err := strconv.ParseInt(fields["__REALTIME_TIMESTAMP"], 10, 64)
		if err != nil {
			continue
		}
		entries = append(entries, journalEntry{time.UnixMicro(micros).UTC(), fields})
	}
	return entries
}

// journalctl writes text as a string, non-UTF-8 data as a byte array, and
// repeated fields as an array of either.
func journalText(value json.RawMessage) string {
	var text string
	if json.Unmarshal(value, &text) == nil {
		return text
	}
	var bytes []uint8
	var numbers []int
	if json.Unmarshal(value, &numbers) == nil {
		for _, n := range numbers {
			bytes = append(bytes, uint8(n))
		}
		return string(bytes)
	}
	var list []json.RawMessage
	if json.Unmarshal(value, &list) == nil && len(list) > 0 {
		return journalText(list[0])
	}
	return ""
}

// fromSystem reports whether the kernel, the journal itself or root wrote this
// entry. Only the journal can set these fields. Any user can send the others,
// including a systemd message ID.
func (e journalEntry) fromSystem() bool {
	return e.fields["_TRANSPORT"] == "kernel" || e.fields["_TRANSPORT"] == "driver" || e.fields["_UID"] == "0"
}

func (e journalEntry) source() string {
	for _, name := range []string{"UNIT", "_SYSTEMD_UNIT", "SYSLOG_IDENTIFIER"} {
		if value := e.fields[name]; value != "" && value != "init.scope" {
			return value
		}
	}
	if e.fields["_TRANSPORT"] == "kernel" {
		return "kernel"
	}
	return "system"
}

func (e journalEntry) severity() string {
	switch e.fields["PRIORITY"] {
	case "0", "1", "2":
		return "critical"
	case "3":
		return "error"
	case "4":
		return "warning"
	}
	return "info"
}

func (e journalEntry) log() Event {
	return Event{At: e.at, Kind: kindLog, Severity: e.severity(), Source: e.source(), Message: e.fields["MESSAGE"]}
}

var (
	oomPattern      = regexp.MustCompile(`(?i)out of memory(?: \([^)]*\))?: killed process|oom-kill:|invoked oom-killer`)
	oomVictim       = regexp.MustCompile(`(?i)killed process \d+ \(([^)]*)\)`)
	segfaultPattern = regexp.MustCompile(`^(\S+?)\[\d+\]:? (segfault at|general protection|trap )|^traps: (\S+?)\[\d+\]`)
	diskPattern     = regexp.MustCompile(`(?i)I/O error|EXT4-fs.*error|XFS.*(corruption|error|shutdown)|BTRFS.*(error|critical)|remounting filesystem read-only|medium error|nvme.*(timeout|reset|abort)|ata\d.*(failed|error|exception)`)
	hardwarePattern = regexp.MustCompile(`(?i)machine check|hardware error|\bmce:|\bEDAC\b.*error|temperature above threshold`)
	panicPattern    = regexp.MustCompile(`(?i)kernel panic|\bBUG:|\bOops\b|soft lockup|hard lockup|blocked for more than \d+ seconds`)
)

func (e journalEntry) incident() (Event, bool) {
	event := e.log()
	message := e.fields["MESSAGE"]
	// The coredump handler gives up root before it writes its entry.
	if !e.fromSystem() && !strings.HasPrefix(e.fields["_SYSTEMD_UNIT"], "systemd-coredump@") {
		return event, false
	}
	switch e.fields["MESSAGE_ID"] {
	case idCoredump:
		name := e.fields["COREDUMP_COMM"]
		if name == "" {
			name = "A process"
		}
		event.Kind, event.Severity = kindCrash, "critical"
		if unit := e.fields["COREDUMP_UNIT"]; unit != "" {
			event.Source = unit
		}
		// The full message carries a stack trace. The name and signal are enough.
		event.Message = name + " crashed"
		if signal := e.fields["COREDUMP_SIGNAL_NAME"]; signal != "" {
			event.Message += " (" + signal + ")"
		}
		return event, true
	case idUnitFailed:
		event.Kind, event.Severity = kindService, "error"
		if strings.HasSuffix(message, "'signal'.") || strings.HasSuffix(message, "'core-dump'.") {
			event.Kind = kindCrash
		}
		return event, true
	case idUnitOOM:
		event.Kind, event.Severity = kindOOM, "critical"
		return event, true
	case idBootFinished:
		event.Kind, event.Severity, event.Source, event.Message = kindBoot, "info", "system", "Server started"
		return event, true
	}
	if e.fields["SYSLOG_IDENTIFIER"] == "systemd-journald" && strings.Contains(message, "uncleanly shut down") {
		// Per-user journals repeat the same message for one outage.
		if !strings.Contains(message, "/system.journal") {
			return event, false
		}
		event.Kind, event.Severity, event.Source = kindPower, "critical", "system"
		event.Message = "The system log was not closed cleanly. This usually follows a power loss, crash or forced reset."
		return event, true
	}
	if e.fields["_TRANSPORT"] != "kernel" {
		return event, false
	}
	event.Source = "kernel"
	important := event.Severity == "critical" || event.Severity == "error"
	switch {
	case oomPattern.MatchString(message):
		victim := oomVictim.FindStringSubmatch(message)
		if victim == nil {
			// The kernel logs several lines per kill. Keep the one naming the victim.
			return event, false
		}
		event.Kind, event.Severity = kindOOM, "critical"
		event.Message = "Out of memory: the kernel killed " + victim[1]
	case segfaultPattern.MatchString(message):
		event.Kind, event.Severity = kindCrash, "error"
	case important && panicPattern.MatchString(message):
		event.Kind, event.Severity = kindCrash, "critical"
	case important && diskPattern.MatchString(message):
		event.Kind, event.Severity = kindDisk, "critical"
	case important && hardwarePattern.MatchString(message):
		event.Kind, event.Severity = kindHardware, "critical"
	default:
		return event, false
	}
	return event, true
}

func hostInfo() Host {
	var host Host
	release, _ := os.ReadFile("/etc/os-release")
	for line := range strings.Lines(string(release)) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "PRETTY_NAME="); ok {
			host.OSName = strings.Trim(value, `"'`)
		}
	}
	kernel, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	host.Kernel = string(kernel)
	uptime, _ := os.ReadFile("/proc/uptime")
	if fields := strings.Fields(string(uptime)); len(fields) > 0 {
		if seconds, err := strconv.ParseFloat(fields[0], 64); err == nil {
			host.BootAt = steadyBoot(time.Now().Add(-time.Duration(seconds * float64(time.Second))))
		}
	}
	load, _ := os.ReadFile("/proc/loadavg")
	if fields := strings.Fields(string(load)); len(fields) >= 3 {
		for _, field := range fields[:3] {
			value, err := strconv.ParseFloat(field, 64)
			if err != nil {
				host.Load = nil
				break
			}
			host.Load = append(host.Load, value)
		}
	}
	_, err := os.Stat("/run/reboot-required")
	host.RebootRequired = err == nil
	return host
}

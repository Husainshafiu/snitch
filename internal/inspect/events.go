package inspect

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	maxIncidents   = 100
	maxLogs        = 200
	maxMessageRune = 400
)

// Event is one line of evidence from the operating system's own log. Repeats
// are folded into the newest occurrence.
type Event struct {
	At       time.Time  `json:"at"`
	FirstAt  *time.Time `json:"firstAt,omitempty"`
	Count    int        `json:"count"`
	Kind     string     `json:"kind"`
	Severity string     `json:"severity"`
	Source   string     `json:"source"`
	Message  string     `json:"message"`
}

// Event kinds. Everything except kindLog is an incident worth surfacing by itself.
const (
	kindOOM      = "oom"
	kindCrash    = "crash"
	kindService  = "service"
	kindDisk     = "disk"
	kindHardware = "hardware"
	kindPower    = "power"
	kindBoot     = "boot"
	kindLog      = "log"
)

type Events struct {
	Incidents []Event `json:"incidents"`
	Logs      []Event `json:"logs"`
	// Notes explain evidence that could not be read, so an empty list is never
	// mistaken for a healthy one.
	Notes []string `json:"notes"`

	found int // Distinct entries before the limits below.
}

// SystemEvents reports crashes and other incidents from the last seven days and
// error-level log entries from the last 24 hours, newest first.
func SystemEvents(ctx context.Context) (Events, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return Events{}, err
	}
	result := systemEvents(ctx)
	incidents, logs := fold(result.Incidents), fold(result.Logs)
	result.found = len(incidents) + len(logs)
	if len(incidents) > maxIncidents || len(logs) > maxLogs {
		result.note(noteTruncated)
	}
	result.Incidents = incidents[:min(len(incidents), maxIncidents)]
	result.Logs = logs[:min(len(logs), maxLogs)]
	if result.Notes == nil {
		result.Notes = []string{}
	}
	return result, nil
}

const noteTruncated = "This log is busy. Older entries from this period may be missing."

func (e *Events) note(text string) {
	if !slices.Contains(e.Notes, text) {
		e.Notes = append(e.Notes, text)
	}
}

// Numbers that vary between repeats: decimals, hexadecimal and long addresses.
// Whole words only, so sda1 and nvme0n1 keep naming their own device.
var (
	digits       = regexp.MustCompile(`\b(?:0x[0-9a-fA-F]+|[0-9]+|[0-9a-fA-F]{8,})\b`)
	mapperDevice = regexp.MustCompile(`\bdm-[0-9]+\b`)
)

// fold sorts newest first and merges entries that differ only in numbers such
// as PIDs and addresses, so one noisy source cannot hide the rest.
func fold(rows []Event) []Event {
	slices.SortStableFunc(rows, func(a, b Event) int { return b.At.Compare(a.At) })
	index := make(map[string]int)
	folded := make([]Event, 0)
	for _, row := range rows {
		row.Source = clean(redact(row.Source), 120)
		row.Message = clean(redact(row.Message), maxMessageRune)
		row.Count = max(row.Count, 1)
		key := row.Kind + "\x00" + row.Severity + "\x00" + row.Source + "\x00" + digits.ReplaceAllString(row.Message, "#")
		if row.Kind == kindDisk {
			key += "\x00" + mapperDevice.FindString(row.Message)
		}
		if i, ok := index[key]; ok {
			folded[i].Count += row.Count
			first := row.At
			folded[i].FirstAt = &first
			continue
		}
		index[key] = len(folded)
		folded = append(folded, row)
	}
	return folded
}

func clean(s string, limit int) string {
	s = strings.Join(strings.FieldsFunc(strings.ToValidUTF8(s, "?"), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	if runes := []rune(s); len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return s
}

var boot struct {
	sync.Mutex
	at time.Time
}

// steadyBoot keeps the first answer while later ones differ only by rounding or
// clock corrections. A real reboot also restarts this program.
func steadyBoot(at time.Time) *time.Time {
	boot.Lock()
	defer boot.Unlock()
	if at = at.UTC().Truncate(time.Second); boot.at.IsZero() || at.Sub(boot.at).Abs() > time.Minute {
		boot.at = at
	}
	at = boot.at
	return &at
}

// Host describes the machine itself. Fields the OS does not expose stay empty.
type Host struct {
	OSName         string     `json:"osName"`
	Kernel         string     `json:"kernel"`
	CPUs           int        `json:"cpus"`
	BootAt         *time.Time `json:"bootAt"`
	Load           []float64  `json:"load"`
	RebootRequired bool       `json:"rebootRequired"`
	Addresses      []string   `json:"addresses"`
}

// busiest keeps the processes worth showing: anything using CPU first, then the
// largest by memory.
func busiest(rows []Process, limit int) []Process {
	rows = slices.Clone(rows)
	cpu := func(p Process) float64 {
		if p.CPUPercent == nil || *p.CPUPercent < 0.1 {
			return 0
		}
		return *p.CPUPercent
	}
	slices.SortStableFunc(rows, func(a, b Process) int {
		return cmp.Or(cmp.Compare(cpu(b), cpu(a)), cmp.Compare(b.RSSBytes, a.RSSBytes))
	})
	return rows[:min(len(rows), limit)]
}

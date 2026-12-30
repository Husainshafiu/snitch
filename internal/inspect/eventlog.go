package inspect

import (
	"encoding/binary"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf16"
)

// Parsing of wevtutil's output has no OS dependency, so it is tested everywhere.

// Event IDs are shared between providers, so match both. Otherwise routine events
// could use up the row limit. Windows rejects a query with more than about 20
// conditions, so the System filter is split.
var windowsIncidentFilters = []struct{ channel, filter string }{
	{"System", "(Provider[@Name='Microsoft-Windows-Kernel-Power'] and EventID=41)" +
		" or (Provider[@Name='Microsoft-Windows-WER-SystemErrorReporting'] and EventID=1001)" +
		" or (Provider[@Name='Service Control Manager'] and (EventID=7031 or EventID=7034 or EventID=7000 or EventID=7023 or EventID=7024))" +
		" or (Provider[@Name='EventLog'] and EventID=6005)"},
	{"System", "(Provider[@Name='disk'] and EventID=7)" +
		" or ((Provider[@Name='Ntfs'] or Provider[@Name='Microsoft-Windows-Ntfs']) and EventID=55)" +
		" or (Provider[@Name='Microsoft-Windows-Resource-Exhaustion-Detector'] and EventID=2004)" +
		" or (Provider[@Name='Microsoft-Windows-WHEA-Logger'] and (Level=1 or Level=2))"},
	{"Application", "(Provider[@Name='Application Error'] and EventID=1000)" +
		" or (Provider[@Name='Application Hang'] and EventID=1002)" +
		" or (Provider[@Name='.NET Runtime'] and EventID=1026)"},
}

func windowsEventQuery(filter string, age time.Duration) string {
	return fmt.Sprintf("*[System[(%s) and TimeCreated[timediff(@SystemTime) <= %d]]]", filter, age.Milliseconds())
}

type windowsEvent struct {
	System struct {
		Provider struct {
			Name string `xml:"Name,attr"`
		}
		EventID     int
		Level       int
		TimeCreated struct {
			SystemTime time.Time `xml:"SystemTime,attr"`
		}
	}
	Data struct {
		Values []string `xml:"Data"`
	} `xml:"EventData"`
	Rendering struct {
		Message string
	} `xml:"RenderingInfo"`
}

// parseWindowsEvents also reports whether it reached the end of the output.
func parseWindowsEvents(output string) ([]windowsEvent, bool) {
	text := strings.Map(func(r rune) rune {
		if r < ' ' && r != '\t' && r != '\n' && r != '\r' || r == 0xfffe || r == 0xffff {
			return -1
		}
		return r
	}, decodeUTF16(output))
	decoder := xml.NewDecoder(strings.NewReader(text))
	decoder.Strict = false
	var events []windowsEvent
	complete := true
	for {
		token, err := decoder.Token()
		if err != nil {
			return events, complete && err == io.EOF
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "Event" {
			continue
		}
		var event windowsEvent
		if decoder.DecodeElement(&event, &start) == nil && !event.System.TimeCreated.SystemTime.IsZero() {
			events = append(events, event)
		} else {
			complete = false
		}
	}
}

// decodeUTF16 accepts little-endian output with or without a byte order mark
// and leaves UTF-8 alone.
func decodeUTF16(s string) string {
	raw := []byte(s)
	if len(raw) >= 2 && raw[0] == 0xff && raw[1] == 0xfe {
		raw = raw[2:]
	} else if len(raw) < 2 || raw[1] != 0 {
		return strings.TrimPrefix(s, "\ufeff")
	}
	units := make([]uint16, len(raw)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(raw[2*i:])
	}
	return string(utf16.Decode(units))
}

func (e windowsEvent) log() Event {
	event := Event{At: e.System.TimeCreated.SystemTime.UTC(), Kind: kindLog, Source: e.System.Provider.Name, Message: e.Rendering.Message}
	switch e.System.Level {
	case 1:
		event.Severity = "critical"
	case 2:
		event.Severity = "error"
	case 3:
		event.Severity = "warning"
	default:
		event.Severity = "info"
	}
	if strings.TrimSpace(event.Message) == "" {
		// The provider's message resources may be missing on this machine.
		event.Message = strings.Join(e.Data.Values, " ")
	}
	return event
}

// Event IDs are only unique within a provider.
func (e windowsEvent) incident() (Event, bool) {
	event := e.log()
	provider := strings.ToLower(e.System.Provider.Name)
	switch id := e.System.EventID; {
	case id == 41 && provider == "microsoft-windows-kernel-power":
		event.Kind, event.Severity, event.Source = kindPower, "critical", "system"
		event.Message = "Server restarted after an unclean shutdown (power loss, crash or forced reset)"
	case id == 1001 && strings.Contains(provider, "systemerrorreporting"):
		event.Kind, event.Severity = kindCrash, "critical"
	case (id == 7031 || id == 7034 || id == 7000 || id == 7023 || id == 7024) && provider == "service control manager":
		event.Kind, event.Severity = kindService, "error"
	case id == 7 && provider == "disk", id == 55 && strings.Contains(provider, "ntfs"):
		event.Kind, event.Severity = kindDisk, "critical"
	case provider == "microsoft-windows-whea-logger":
		event.Kind = kindHardware
	case id == 2004 && strings.Contains(provider, "resource-exhaustion"):
		event.Kind, event.Severity = kindOOM, "critical"
	case id == 6005 && provider == "eventlog":
		event.Kind, event.Severity, event.Source, event.Message = kindBoot, "info", "system", "Server started"
	case id == 1000 && provider == "application error", id == 1002 && provider == "application hang", id == 1026 && provider == ".net runtime":
		event.Kind, event.Severity = kindCrash, "error"
	default:
		return event, false
	}
	return event, true
}

// windowsName corrects the registry, which still calls Windows 11 Windows 10.
func windowsName(name string, build uint32) string {
	if rest, ok := strings.CutPrefix(name, "Windows 10"); ok && build >= 22000 {
		return "Windows 11" + rest
	}
	return name
}

package inspect

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"time"
)

// Kinds are the only inspections the server can request. None takes an argument.
var Kinds = []string{"host", "processes", "services", "events"}

const (
	// MaxReport bounds one reply. Servers should enforce the same limit.
	MaxReport    = 256 << 10
	maxProcesses = 300
	maxServices  = 1000
)

type Report struct {
	Kind      string    `json:"kind"`
	At        time.Time `json:"at"`
	Error     string    `json:"error,omitempty"`
	Total     int       `json:"total"`
	Host      *Host     `json:"host,omitempty"`
	Processes []Process `json:"processes,omitempty"`
	Services  []Service `json:"services,omitempty"`
	Events    *Events   `json:"events,omitempty"`
}

// Encode runs one inspection. A failure becomes part of the reply so that a
// missing service manager never drops the monitoring connection.
func Encode(ctx context.Context, kind string) ([]byte, error) {
	report := Report{Kind: kind, At: time.Now().UTC()}
	var err error
	switch kind {
	case "host":
		var host Host
		host, err = HostInfo(ctx)
		report.Host = &host
	case "processes":
		var rows []Process
		rows, err = Processes(ctx)
		report.Total = len(rows)
		report.Processes = busiest(rows, maxProcesses)
	case "services":
		var rows []Service
		rows, err = Services(ctx)
		report.Total = len(rows)
		// Failed units come first so a size limit can never hide them.
		slices.SortStableFunc(rows, func(a, b Service) int { return serviceRank(a) - serviceRank(b) })
		report.Services = rows[:min(len(rows), maxServices)]
	case "events":
		var events Events
		events, err = SystemEvents(ctx)
		report.Events = &events
		report.Total = events.found
	default:
		return nil, errors.New("unknown inspection")
	}
	if err != nil {
		report = Report{Kind: kind, At: report.At, Error: reason(kind, err)}
	}
	return fit(report)
}

func serviceRank(s Service) int {
	switch s.State {
	case "failed":
		return 0
	case "active", "running":
		return 1
	case "unloaded":
		return 3
	}
	return 2
}

// OS errors can contain local paths. Send a fixed explanation instead.
func reason(kind string, err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "The VM took too long to respond."
	case errors.Is(err, errTooLarge):
		return "The list is too large to send."
	case kind == "services":
		return "The agent could not list services. The service manager may be missing or blocked."
	}
	return "The agent could not read this from the operating system."
}

func fit(report Report) ([]byte, error) {
	if report.Events != nil {
		events := *report.Events
		report.Events = &events
	}
	for {
		payload, err := json.Marshal(report)
		if err != nil || len(payload) <= MaxReport {
			return payload, err
		}
		// Every list is ordered by importance, so trim from the end.
		switch {
		case len(report.Processes) > 1:
			report.Processes = report.Processes[:len(report.Processes)*3/4]
		case len(report.Services) > 1:
			report.Services = report.Services[:len(report.Services)*3/4]
		case report.Events != nil && len(report.Events.Logs) > 0:
			report.Events.Logs = report.Events.Logs[:len(report.Events.Logs)*3/4]
			report.Events.note(noteTruncated)
		case report.Events != nil && len(report.Events.Incidents) > 0:
			report.Events.Incidents = report.Events.Incidents[:len(report.Events.Incidents)*3/4]
			report.Events.note(noteTruncated)
		default:
			return nil, errTooLarge
		}
	}
}

// HostInfo reports identity, uptime and load.
func HostInfo(ctx context.Context) (Host, error) {
	if err := ctx.Err(); err != nil {
		return Host{}, err
	}
	host := hostInfo()
	host.CPUs = cpuCount()
	host.OSName = clean(host.OSName, 120)
	host.Kernel = clean(host.Kernel, 120)
	host.Addresses = []string{}
	addresses, _ := net.InterfaceAddrs()
	for _, address := range addresses {
		ip, ok := address.(*net.IPNet)
		if ok && ip.IP.IsGlobalUnicast() && len(host.Addresses) < 16 {
			host.Addresses = append(host.Addresses, ip.IP.String())
		}
	}
	return host, nil
}

package inspect

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func systemEvents(ctx context.Context) Events {
	var result Events
	system, err := windows.GetSystemDirectory()
	if err != nil {
		result.Notes = append(result.Notes, "The Windows event log is unavailable.")
		return result
	}
	type query struct {
		channel, filter string
		age             time.Duration
		limit           int
		output          string
		err             error
	}
	var queries []*query
	for _, incident := range windowsIncidentFilters {
		queries = append(queries, &query{channel: incident.channel, filter: incident.filter, age: 7 * 24 * time.Hour, limit: 200})
	}
	logsFrom := len(queries)
	for _, channel := range []string{"System", "Application"} {
		queries = append(queries, &query{channel: channel, filter: "Level=1 or Level=2", age: 24 * time.Hour, limit: 300})
	}
	// Together, so a slow log leaves time for the others.
	var running sync.WaitGroup
	for _, q := range queries {
		running.Go(func() {
			// wevtutil rejects /reversedirection, so use the short name.
			q.output, q.err = managerOutput(ctx, filepath.Join(system, "wevtutil.exe"), "query-events", q.channel,
				"/query:"+windowsEventQuery(q.filter, q.age), fmt.Sprintf("/count:%d", q.limit),
				"/rd:true", "/format:RenderedXml", "/uni:true")
		})
	}
	running.Wait()
	for i, q := range queries {
		// Newest first, so output cut at the limit still has the latest events.
		tooLarge := errors.Is(q.err, errTooLarge)
		if q.err != nil && !tooLarge {
			result.note("The agent could not read the Windows " + q.channel + " log: " + failure(q.err) + ".")
			continue
		}
		events, complete := parseWindowsEvents(q.output)
		if !complete && !tooLarge {
			result.note("Part of the Windows " + q.channel + " log could not be read.")
		}
		if tooLarge || len(events) >= q.limit {
			result.note(noteTruncated)
		}
		for _, event := range events {
			if i >= logsFrom {
				result.Logs = append(result.Logs, event.log())
			} else if incident, ok := event.incident(); ok {
				result.Incidents = append(result.Incidents, incident)
			}
		}
	}
	return result
}

func hostInfo() Host {
	var host Host
	version := windows.RtlGetVersion()
	host.Kernel = fmt.Sprintf("%d.%d.%d", version.MajorVersion, version.MinorVersion, version.BuildNumber)
	host.OSName = "Windows"
	if key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE); err == nil {
		if name, _, err := key.GetStringValue("ProductName"); err == nil {
			host.OSName = windowsName(name, version.BuildNumber)
		}
		key.Close()
	}
	host.BootAt = steadyBoot(time.Now().Add(-windows.DurationSinceBoot()))
	if key, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SOFTWARE\Microsoft\Windows\CurrentVersion\WindowsUpdate\Auto Update\RebootRequired`, registry.QUERY_VALUE); err == nil {
		host.RebootRequired = true
		key.Close()
	}
	return host
}

package inspect

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/load"
	"golang.org/x/sys/unix"
)

const crashReports = "/Library/Logs/DiagnosticReports"

// Reports are named PROCESS-YYYY-MM-DD-HHMMSS[.host].ips.
var crashReportDate = regexp.MustCompile(`[-_]\d{4}-\d{2}-\d{2}[-_].*$`)

func systemEvents(ctx context.Context) Events {
	result := crashEvents(ctx, crashReports, time.Now().Add(-7*24*time.Hour))
	result.Notes = append(result.Notes, "On macOS the agent lists system crash reports only. Use Console for the full log.")
	return result
}

func crashEvents(ctx context.Context, dir string, since time.Time) Events {
	var result Events
	files, err := os.ReadDir(dir)
	if err != nil {
		result.Notes = append(result.Notes, "The agent cannot read macOS crash reports. Run it as an administrator to include them.")
		return result
	}
	for _, file := range files {
		if ctx.Err() != nil || len(result.Incidents) >= maxEntries {
			break
		}
		extension := filepath.Ext(file.Name())
		// Other extensions are resource usage reports, not crashes.
		if extension != ".ips" && extension != ".crash" && extension != ".panic" {
			continue
		}
		info, err := file.Info()
		if err != nil || !info.Mode().IsRegular() || info.ModTime().Before(since) {
			continue
		}
		name := crashReportDate.ReplaceAllString(strings.TrimSuffix(file.Name(), extension), "")
		kind := ""
		if extension == ".ips" {
			kind = reportType(filepath.Join(dir, file.Name()))
		}
		// A simulated fault is a warning about a process that kept running.
		if strings.HasPrefix(name, "ExcUserFault_") || kind != "" && !slices.Contains(crashTypes, kind) {
			continue
		}
		event := Event{At: info.ModTime().UTC(), Kind: kindCrash, Severity: "error", Source: name, Message: name + " crashed"}
		if extension == ".panic" || kind == typePanic {
			event.Severity, event.Source, event.Message = "critical", "kernel", "Kernel panic"
		} else if kind == typeJetsam || name == "JetsamEvent" {
			event.Kind, event.Source, event.Message = kindOOM, "kernel", "Memory pressure: macOS ended processes"
		}
		result.Incidents = append(result.Incidents, event)
	}
	return result
}

const (
	typePanic  = "210"
	typeJetsam = "298"
)

// Report types that mean something stopped. 109 is the older crash type.
var crashTypes = []string{"109", "309", typePanic, typeJetsam}

// reportType reads the type from the JSON on a report's first line. It is
// empty if the report cannot be read.
func reportType(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	line, _ := bufio.NewReader(io.LimitReader(file, 16<<10)).ReadBytes('\n')
	var header struct {
		Type string `json:"bug_type"`
	}
	json.Unmarshal(line, &header)
	return header.Type
}

func hostInfo() Host {
	var host Host
	if version, err := unix.Sysctl("kern.osproductversion"); err == nil {
		host.OSName = "macOS " + version
	}
	host.Kernel, _ = unix.Sysctl("kern.osrelease")
	if boot, err := unix.SysctlTimeval("kern.boottime"); err == nil {
		at := time.Unix(boot.Unix()).UTC().Truncate(time.Second)
		host.BootAt = &at
	}
	if average, err := load.Avg(); err == nil {
		host.Load = []float64{average.Load1, average.Load5, average.Load15}
	}
	return host
}

// Package inspect provides read-only, on-demand host inventories.
package inspect

import (
	"context"
	"errors"
	"sort"
	"time"
)

const maxEntries = 8192

var errTooLarge = errors.New("inventory exceeds snapshot limit")

type Process struct {
	PID            int32  `json:"pid"`
	Name           string `json:"name"`
	RSSBytes       uint64 `json:"rssBytes"`
	RSSUnavailable bool   `json:"rssUnavailable,omitempty"`
	// Share of the whole machine's CPU over about a second, 0 to 100.
	CPUPercent *float64 `json:"cpuPercent"`

	cpuTime time.Duration
	hasCPU  bool
}

type Service struct {
	Name          string `json:"name"`
	State         string `json:"state"`
	SubState      string `json:"subState,omitempty"`
	UnitFileState string `json:"unitFileState,omitempty"`
	DisplayName   string `json:"displayName,omitempty"`
}

// Processes reports visible processes, largest resident set first. Only kernel
// names are used. gopsutil's Unix Name can fall back to reading argv.
func Processes(ctx context.Context) ([]Process, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	before, err := processes(ctx)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(time.Second):
	}
	rows, err := processes(ctx)
	if err != nil {
		return nil, err
	}
	measureCPU(before, rows, time.Since(start), cpuCount())
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].RSSBytes == rows[j].RSSBytes {
			return rows[i].PID < rows[j].PID
		}
		return rows[i].RSSBytes > rows[j].RSSBytes
	})
	return rows, ctx.Err()
}

// measureCPU compares two inventories. A process that started in between, or
// whose PID was reused by one with less CPU time, has no reading yet.
func measureCPU(before, after []Process, elapsed time.Duration, cpus int) {
	previous := make(map[int32]Process, len(before))
	for _, p := range before {
		previous[p.PID] = p
	}
	for i := range after {
		p := &after[i]
		old, ok := previous[p.PID]
		if !ok || !p.hasCPU || !old.hasCPU || old.Name != p.Name || p.cpuTime < old.cpuTime || elapsed <= 0 || cpus < 1 {
			continue
		}
		percent := min(100*float64(p.cpuTime-old.cpuTime)/float64(elapsed)/float64(cpus), 100)
		p.CPUPercent = &percent
	}
}

// Services reports the services visible to the current account by name.
func Services(ctx context.Context) ([]Service, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := services(ctx)
	if err != nil {
		return nil, err
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	return rows, ctx.Err()
}

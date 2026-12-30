package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"runtime"
	"slices"
	"testing"

	"github.com/shirou/gopsutil/v4/cpu"
)

func TestCPUPercent(t *testing.T) {
	tests := []struct {
		name          string
		os            string
		before, after cpu.TimesStat
		want          float64
		unavailable   bool
	}{
		{
			name:   "CPU busy excludes Linux guest duplication and I/O wait",
			os:     "linux",
			before: cpu.TimesStat{User: 100, Nice: 10, Idle: 100, Iowait: 10, Guest: 25, GuestNice: 5},
			after:  cpu.TimesStat{User: 110, Nice: 20, Idle: 110, Iowait: 20, Guest: 30, GuestNice: 10},
			want:   50,
		},
		{
			name:   "CPU busy excludes Windows interrupt duplication",
			os:     "windows",
			before: cpu.TimesStat{System: 20, Idle: 20, Irq: 5},
			after:  cpu.TimesStat{System: 30, Idle: 30, Irq: 10},
			want:   50,
		},
		{
			name:   "Linux can revise I/O wait downward",
			os:     "linux",
			before: cpu.TimesStat{User: 100, Idle: 200, Iowait: 20},
			after:  cpu.TimesStat{User: 130, Idle: 210, Iowait: 19},
			want:   75,
		},
		{
			name:  "an idle interval is a real zero",
			after: cpu.TimesStat{Idle: 10},
			want:  0,
		},
		{
			name:        "no ticks yet",
			unavailable: true,
		},
		{
			name:        "counter decrease despite growing total",
			before:      cpu.TimesStat{User: 10, System: 6},
			after:       cpu.TimesStat{User: 20, System: 5, Idle: 10},
			unavailable: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := cpuPercent(test.os, test.before, test.after)
			if test.unavailable {
				if got != nil {
					t.Fatalf("got %g for an unavailable interval", *got)
				}
				return
			}
			if got == nil || *got != test.want {
				t.Fatalf("got %v, want %g", got, test.want)
			}
		})
	}
}

func TestCounterResetReportsWarning(t *testing.T) {
	collector := New()
	collector.hasCPU = true
	collector.lastCPU = cpu.TimesStat{User: 1e30}
	percent, err := collector.sampleCPU(t.Context())
	if percent != nil || err == nil {
		t.Fatal("a counter reset after warm-up should report an unavailable reading")
	}
}

func TestLimitVolumesRetainsFullest(t *testing.T) {
	var snapshot Snapshot
	for i := range maxVolumes {
		snapshot.addVolume(fmt.Sprintf("/mnt/%02d", i), math.MaxUint64, math.MaxUint64/2)
	}
	const almostFull = "/mnt/large-data"
	snapshot.addVolume(almostFull, math.MaxUint64, math.MaxUint64/2-1)
	const leastFull = "/mnt/small-empty"
	snapshot.addVolume(leastFull, 20, 15)
	snapshot.limitVolumes()

	if len(snapshot.Volumes) != maxVolumes {
		t.Fatalf("got %d volumes, want %d", len(snapshot.Volumes), maxVolumes)
	}
	if !slices.ContainsFunc(snapshot.Volumes, func(v Volume) bool { return v.Mount == almostFull }) {
		t.Fatalf("fullest mount %s was omitted", almostFull)
	}
	if slices.ContainsFunc(snapshot.Volumes, func(v Volume) bool { return v.Mount == leastFull }) {
		t.Fatalf("least full mount %s was retained", leastFull)
	}
	wantWarning := fmt.Sprintf("storage readings limited to %d fullest volumes", maxVolumes)
	if !slices.Equal(snapshot.Warnings, []string{wantWarning}) {
		t.Fatalf("got warnings %v, want %q", snapshot.Warnings, wantWarning)
	}
}

func TestFirstSample(t *testing.T) {
	got := New().Sample(t.Context())
	if got.Hostname == "" || got.OS != runtime.GOOS || got.Arch != runtime.GOARCH {
		t.Fatalf("invalid host identity: %+v", got)
	}
	if got.CPUPercent != nil {
		t.Fatalf("expected no CPU delta for the first sample, got %g", *got.CPUPercent)
	}
	if !got.RAMKnown || got.RAMTotalBytes == 0 || got.RAMAvailableBytes > got.RAMTotalBytes {
		t.Fatalf("invalid physical memory reading: %+v", got)
	}
	if !got.SwapKnown || got.SwapUsedBytes > got.SwapTotalBytes {
		t.Fatalf("invalid swap reading: %+v", got)
	}
	if got.Volumes == nil || len(got.Volumes) > maxVolumes {
		t.Fatalf("invalid volume list: %+v", got.Volumes)
	}
	for _, volume := range got.Volumes {
		if volume.Mount == "" || volume.TotalBytes == 0 || volume.FreeBytes > volume.TotalBytes {
			t.Fatalf("invalid volume counters: %+v", volume)
		}
	}
	value, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(value, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"hostname", "os", "arch", "cpuPercent", "ramKnown", "ramTotalBytes", "ramAvailableBytes",
		"swapKnown", "swapTotalBytes", "swapUsedBytes", "volumes", "warnings"} {
		if _, ok := fields[key]; !ok {
			t.Errorf("missing JSON field %q", key)
		}
	}
	if string(fields["cpuPercent"]) != "null" {
		t.Errorf("initial CPU should be JSON null, got %s", fields["cpuPercent"])
	}
}

func TestStalledStorageDoesNotBlockOtherReadings(t *testing.T) {
	c := New()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	release := make(chan struct{})
	defer close(release)
	var first, second Snapshot
	c.collectVolumes(ctx, &first, func(context.Context, *Snapshot) { cancel(); <-release })
	c.collectVolumes(t.Context(), &second, func(context.Context, *Snapshot) { t.Error("started overlapping probe") })
	if len(first.Warnings) != 1 || len(second.Warnings) != 1 {
		t.Fatal("missing probe warnings")
	}
}

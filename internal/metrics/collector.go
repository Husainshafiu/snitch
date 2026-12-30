package metrics

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"math/bits"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/common"
	"github.com/shirou/gopsutil/v4/cpu"
)

const (
	maxVolumes       = 32
	maxVolumeEntries = 512
	maxWarnings      = 32
)

type Volume struct {
	Mount      string `json:"mount"`
	TotalBytes uint64 `json:"totalBytes"`
	FreeBytes  uint64 `json:"freeBytes"`
}

type Snapshot struct {
	Hostname          string   `json:"hostname"`
	OS                string   `json:"os"`
	Arch              string   `json:"arch"`
	CPUPercent        *float64 `json:"cpuPercent"`
	RAMKnown          bool     `json:"ramKnown"`
	RAMTotalBytes     uint64   `json:"ramTotalBytes"`
	RAMAvailableBytes uint64   `json:"ramAvailableBytes"`
	SwapKnown         bool     `json:"swapKnown"`
	SwapTotalBytes    uint64   `json:"swapTotalBytes"`
	SwapUsedBytes     uint64   `json:"swapUsedBytes"`
	CommitTotalBytes  *uint64  `json:"commitTotalBytes,omitempty"`
	CommitLimitBytes  *uint64  `json:"commitLimitBytes,omitempty"`
	Volumes           []Volume `json:"volumes"`
	Warnings          []string `json:"warnings"`
}

type Collector struct {
	diskMu  sync.Mutex
	cpuMu   sync.Mutex
	lastCPU cpu.TimesStat
	hasCPU  bool
}

func New() *Collector {
	return &Collector{}
}

func (c *Collector) Sample(ctx context.Context) Snapshot {
	result := Snapshot{
		OS:       runtime.GOOS,
		Arch:     runtime.GOARCH,
		Volumes:  []Volume{},
		Warnings: []string{},
	}
	var err error
	result.Hostname, err = os.Hostname()
	if err != nil {
		result.warn("hostname unavailable: %v", err)
	}
	if err := ctx.Err(); err != nil {
		result.warn("sampling canceled: %v", err)
		return result
	}
	if runtime.GOOS == "linux" {
		// Match the local kernel and mount namespace used for swap and disk usage.
		ctx = context.WithValue(ctx, common.EnvKey, common.EnvMap{
			common.HostProcEnvKey:    "/proc",
			common.HostProcMountinfo: "/proc/self/mountinfo",
		})
	}
	result.CPUPercent, err = c.sampleCPU(ctx)
	if err != nil {
		result.warn("CPU unavailable: %v", err)
	}
	sampleMemory(ctx, &result)
	c.collectVolumes(ctx, &result, sampleVolumes)
	return result
}

// Some filesystem calls cannot be interrupted. Never stack more than one
// outstanding probe or allow it to block CPU and memory reporting.
func (c *Collector) collectVolumes(ctx context.Context, result *Snapshot, probe func(context.Context, *Snapshot)) {
	if !c.diskMu.TryLock() {
		result.warn("previous storage probe is still running")
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	done := make(chan Snapshot, 1)
	go func() {
		disks := Snapshot{Volumes: []Volume{}}
		probe(ctx, &disks)
		disks.limitVolumes()
		c.diskMu.Unlock()
		done <- disks
	}()
	select {
	case disks := <-done:
		result.Volumes = disks.Volumes
		for _, warning := range disks.Warnings {
			result.warn("%s", warning)
		}
	case <-ctx.Done():
		result.warn("storage probe interrupted: %v", ctx.Err())
	}
}

func (c *Collector) sampleCPU(ctx context.Context) (*float64, error) {
	c.cpuMu.Lock()
	defer c.cpuMu.Unlock()

	times, err := cpu.TimesWithContext(ctx, false)
	if err != nil {
		return nil, err
	}
	if len(times) != 1 {
		return nil, fmt.Errorf("expected one aggregate CPU reading, found %d", len(times))
	}

	previous, hadPrevious := c.lastCPU, c.hasCPU
	c.lastCPU, c.hasCPU = times[0], true
	if !hadPrevious {
		return nil, nil
	}
	percent := cpuPercent(runtime.GOOS, previous, times[0])
	if percent == nil {
		return nil, fmt.Errorf("CPU counters reset or did not advance")
	}
	return percent, nil
}

func cpuPercent(goos string, before, after cpu.TimesStat) *float64 {
	// Linux user/nice already include guest ticks. On Windows kernel time
	// already includes interrupts. Treat I/O wait as idle CPU capacity.
	beforeBusy := [...]float64{before.User, before.Nice, before.System, before.Irq, before.Softirq, before.Steal}
	afterBusy := [...]float64{after.User, after.Nice, after.System, after.Irq, after.Softirq, after.Steal}
	if goos == "windows" {
		beforeBusy[3], afterBusy[3] = 0, 0
	}
	var busy float64
	for i, previous := range beforeBusy {
		delta := afterBusy[i] - previous
		if !validDelta(delta) {
			return nil
		}
		busy += delta
	}
	idle := after.Idle - before.Idle
	wait := after.Iowait - before.Iowait
	if goos == "linux" && wait < 0 && !math.IsInf(wait, -1) {
		// Linux can revise its I/O wait counter downward between readings.
		wait = 0
	}
	total := busy + idle + wait
	if !validDelta(idle) || !validDelta(wait) || !validDelta(total) || total == 0 {
		return nil
	}
	percent := busy / total * 100
	return &percent
}

func validDelta(delta float64) bool {
	return delta >= 0 && !math.IsInf(delta, 0)
}

func (s *Snapshot) setRAM(total, available uint64) {
	if total == 0 || available > total {
		s.warn("physical memory unavailable: invalid counters")
		return
	}
	s.RAMKnown, s.RAMTotalBytes, s.RAMAvailableBytes = true, total, available
}

func (s *Snapshot) setSwap(total, used uint64) {
	if used > total {
		s.warn("swap unavailable: invalid counters")
		return
	}
	s.SwapKnown, s.SwapTotalBytes, s.SwapUsedBytes = true, total, used
}

func (s *Snapshot) addVolume(mount string, total, free uint64) {
	if total == 0 || free > total {
		s.warn("storage counters unavailable for %q", mount)
		return
	}
	s.Volumes = append(s.Volumes, Volume{Mount: mount, TotalBytes: total, FreeBytes: free})
}

func (s *Snapshot) limitVolumes() {
	if len(s.Volumes) <= maxVolumes {
		return
	}
	s.warn("storage readings limited to %d fullest volumes", maxVolumes)
	slices.SortStableFunc(s.Volumes, compareFreeFraction)
	s.Volumes = s.Volumes[:maxVolumes]
	slices.SortStableFunc(s.Volumes, func(a, b Volume) int {
		return compareMount(a.Mount, b.Mount)
	})
}

func compareFreeFraction(a, b Volume) int {
	// Compare the free/total ratios without rounding or overflowing byte counts.
	leftHigh, leftLow := bits.Mul64(a.FreeBytes, b.TotalBytes)
	rightHigh, rightLow := bits.Mul64(b.FreeBytes, a.TotalBytes)
	if leftHigh != rightHigh {
		return cmp.Compare(leftHigh, rightHigh)
	}
	return cmp.Compare(leftLow, rightLow)
}

func (s *Snapshot) warn(format string, args ...any) {
	if len(s.Warnings) < maxWarnings {
		s.Warnings = append(s.Warnings, fmt.Sprintf(format, args...))
	} else if len(s.Warnings) == maxWarnings {
		s.Warnings = append(s.Warnings, "additional warnings omitted")
	}
}

func compareMount(a, b string) int {
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
}

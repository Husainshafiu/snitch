//go:build darwin || linux

package metrics

import (
	"context"

	"github.com/shirou/gopsutil/v4/mem"
)

func sampleMemory(ctx context.Context, result *Snapshot) {
	physical, err := mem.VirtualMemoryWithContext(ctx)
	if err != nil {
		result.warn("physical memory unavailable: %v", err)
	} else {
		result.setRAM(physical.Total, physical.Available)
	}
	total, used, err := swapUsage(ctx)
	if err != nil {
		result.warn("swap unavailable: %v", err)
	} else {
		result.setSwap(total, used)
	}
}

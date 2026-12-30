//go:build linux || darwin

package inspect

import (
	"context"
	"runtime"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

func processes(ctx context.Context) ([]Process, error) {
	rows, err := processNames(ctx)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := process.Process{Pid: rows[i].PID}
		mem, err := p.MemoryInfoWithContext(ctx)
		if err != nil || mem == nil {
			rows[i].RSSUnavailable = true
			continue
		}
		// macOS can return an all-zero record for an inaccessible task. On
		// Linux it is a kernel thread, which still uses CPU time.
		if runtime.GOOS == "darwin" && mem.RSS == 0 && mem.VMS == 0 {
			rows[i].RSSUnavailable = true
			continue
		}
		rows[i].RSSBytes = mem.RSS
		if used, err := p.TimesWithContext(ctx); err == nil && used != nil {
			rows[i].cpuTime = time.Duration((used.User + used.System) * float64(time.Second))
			rows[i].hasCPU = true
		}
	}
	return rows, nil
}

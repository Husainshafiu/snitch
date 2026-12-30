package inspect

import (
	"context"
	"runtime"

	"golang.org/x/sys/unix"
)

func processNames(_ context.Context) ([]Process, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	procs = procs[:min(len(procs), maxEntries)]
	rows := make([]Process, 0, len(procs))
	for _, p := range procs {
		rows = append(rows, Process{PID: p.Proc.P_pid, Name: unix.ByteSliceToString(p.Proc.P_comm[:])})
	}
	return rows, nil
}

func cpuCount() int { return runtime.NumCPU() }

func services(ctx context.Context) ([]Service, error) {
	output, err := managerOutput(ctx, "/bin/launchctl", "print", "system")
	if err != nil {
		return nil, err
	}
	return launchdServices(output)
}

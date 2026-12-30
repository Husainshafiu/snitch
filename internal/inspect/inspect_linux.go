package inspect

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/shirou/gopsutil/v4/common"
	"github.com/shirou/gopsutil/v4/process"
)

func processNames(ctx context.Context) ([]Process, error) {
	pids, err := process.PidsWithContext(ctx)
	if err != nil {
		return nil, err
	}
	pids = pids[:min(len(pids), maxEntries)]
	// Match the procfs root gopsutil uses to enumerate PIDs and read statm.
	env, _ := ctx.Value(common.EnvKey).(common.EnvMap)
	procRoot := env[common.HostProcEnvKey]
	if procRoot == "" {
		procRoot = os.Getenv(string(common.HostProcEnvKey))
	}
	if procRoot == "" {
		procRoot = "/proc"
	}

	rows := make([]Process, 0, len(pids))
	for _, pid := range pids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(int(pid)), "comm"))
		if err == nil {
			rows = append(rows, Process{PID: pid, Name: strings.TrimSuffix(string(name), "\n")})
		}
	}
	return rows, nil
}

// cpuCount matches what CPU time is measured against. runtime.NumCPU can be
// lower, since it is fixed at startup and follows the agent's own CPU affinity.
func cpuCount() int {
	stat, _ := os.ReadFile("/proc/stat")
	if n := countCPUs(string(stat)); n > 0 {
		return n
	}
	return runtime.NumCPU()
}

func countCPUs(stat string) int {
	n := 0
	for line := range strings.Lines(stat) {
		if len(line) > 3 && strings.HasPrefix(line, "cpu") && line[3] >= '0' && line[3] <= '9' {
			n++
		}
	}
	return n
}

func services(ctx context.Context) ([]Service, error) {
	path := "/usr/bin/systemctl"
	if _, err := os.Stat(path); os.IsNotExist(err) {
		path = "/bin/systemctl"
	}
	units, err := managerOutput(ctx, path, "list-units", "--type=service", "--all", "--plain", "--full", "--no-legend", "--no-pager")
	if err != nil {
		return nil, err
	}
	files, err := managerOutput(ctx, path, "list-unit-files", "--type=service", "--full", "--no-legend", "--no-pager")
	if err != nil {
		return nil, err
	}
	return systemdServices(units, files)
}

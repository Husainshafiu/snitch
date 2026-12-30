package inspect

import (
	"context"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Query the OS snapshot directly. Importing gopsutil/process on Windows
// attempts to enable SeDebugPrivilege during package initialization.
func processes(ctx context.Context) ([]Process, error) {
	var buf []byte
	var size uint32 = 512 << 10
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if size > 16<<20 {
			return nil, errTooLarge
		}
		buf = make([]byte, size)
		var needed uint32
		err := windows.NtQuerySystemInformation(windows.SystemProcessInformation, unsafe.Pointer(&buf[0]), size, &needed)
		if err == nil {
			break
		}
		if err != windows.STATUS_INFO_LENGTH_MISMATCH {
			return nil, err
		}
		size = max(size*2, needed)
	}

	rows := make([]Process, 0)
	for {
		p := (*windows.SYSTEM_PROCESS_INFORMATION)(unsafe.Pointer(&buf[0]))
		name := p.ImageName.String()
		if p.UniqueProcessID == 0 {
			name = "System Idle Process"
		}
		rows = append(rows, Process{
			PID: int32(p.UniqueProcessID), Name: name, RSSBytes: uint64(p.WorkingSetSize),
			// Counted in 100 ns units. The idle process accrues unused time.
			cpuTime: time.Duration(p.UserTime+p.KernelTime) * 100, hasCPU: p.UniqueProcessID != 0,
		})
		if p.NextEntryOffset == 0 || len(rows) >= maxEntries {
			return rows, nil
		}
		buf = buf[p.NextEntryOffset:]
	}
}

// cpuCount covers every processor group. runtime.NumCPU covers only the ones
// this process may use.
func cpuCount() int {
	if n := windows.GetActiveProcessorCount(windows.ALL_PROCESSOR_GROUPS); n > 0 {
		return int(n)
	}
	return runtime.NumCPU()
}

var serviceStates = map[uint32]string{
	windows.SERVICE_STOPPED:          "stopped",
	windows.SERVICE_START_PENDING:    "start_pending",
	windows.SERVICE_STOP_PENDING:     "stop_pending",
	windows.SERVICE_RUNNING:          "running",
	windows.SERVICE_CONTINUE_PENDING: "continue_pending",
	windows.SERVICE_PAUSE_PENDING:    "pause_pending",
	windows.SERVICE_PAUSED:           "paused",
}

// Windows leaves these stopped with an error code during normal use.
// MapsBroker, the Downloaded Maps Manager, reports "not supported".
var expectedStops = map[string]syscall.Errno{"MapsBroker": windows.ERROR_NOT_SUPPORTED}

func services(ctx context.Context) ([]Service, error) {
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT|windows.SC_MANAGER_ENUMERATE_SERVICE)
	if err != nil {
		return nil, err
	}
	defer windows.CloseServiceHandle(scm)

	// One SCM page contains both status records and their UTF-16 strings.
	buf := make([]byte, 256*1024)
	rows := make([]Service, 0)
	var resume uint32
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var needed, count uint32
		err := windows.EnumServicesStatusEx(scm, windows.SC_ENUM_PROCESS_INFO,
			windows.SERVICE_WIN32, windows.SERVICE_STATE_ALL, &buf[0], uint32(len(buf)),
			&needed, &count, &resume, nil)
		if err != nil && (err != windows.ERROR_MORE_DATA || count == 0) {
			return nil, err
		}
		if int(count) > maxEntries-len(rows) {
			return nil, errTooLarge
		}
		page := unsafe.Slice((*windows.ENUM_SERVICE_STATUS_PROCESS)(unsafe.Pointer(&buf[0])), count)
		for _, item := range page {
			state := serviceStates[item.ServiceStatusProcess.CurrentState]
			if state == "" {
				state = "unknown"
			}
			// Windows has no failed state. A service that was started and then
			// stopped with an error is the equivalent.
			if exit := syscall.Errno(item.ServiceStatusProcess.Win32ExitCode); state == "stopped" &&
				exit != windows.ERROR_SUCCESS && exit != windows.ERROR_SERVICE_NEVER_STARTED &&
				expectedStops[windows.UTF16PtrToString(item.ServiceName)] != exit {
				state = "failed"
			}
			rows = append(rows, Service{
				Name:        windows.UTF16PtrToString(item.ServiceName),
				DisplayName: windows.UTF16PtrToString(item.DisplayName),
				State:       state,
				// Blank when this account may not read the configuration.
				UnitFileState: startType(scm, item.ServiceName),
			})
		}
		if err == nil {
			return rows, nil
		}
	}
}

func startType(scm windows.Handle, name *uint16) string {
	service, err := windows.OpenService(scm, name, windows.SERVICE_QUERY_CONFIG)
	if err != nil {
		return ""
	}
	defer windows.CloseServiceHandle(service)
	// The documented maximum for this structure and its strings is 8 KiB.
	var buf [1024]uint64
	config := (*windows.QUERY_SERVICE_CONFIG)(unsafe.Pointer(&buf[0]))
	var needed uint32
	if windows.QueryServiceConfig(service, config, uint32(unsafe.Sizeof(buf)), &needed) != nil {
		return ""
	}
	switch config.StartType {
	case windows.SERVICE_AUTO_START, windows.SERVICE_BOOT_START, windows.SERVICE_SYSTEM_START:
		return "automatic"
	case windows.SERVICE_DEMAND_START:
		return "manual"
	case windows.SERVICE_DISABLED:
		return "disabled"
	}
	return ""
}

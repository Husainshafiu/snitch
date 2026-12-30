package metrics

import (
	"context"
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	psapi                 = windows.NewLazySystemDLL("psapi.dll")
	getPerformanceInfo    = psapi.NewProc("GetPerformanceInfo")
	enumPageFiles         = psapi.NewProc("EnumPageFilesW")
	enumPageFilesCallback = windows.NewCallback(addPageFile)
)

// The Win32 PSAPI reports these sizes in pages, using pointer-sized fields.
type performanceInformation struct {
	size              uint32
	commitTotal       uintptr
	commitLimit       uintptr
	commitPeak        uintptr
	physicalTotal     uintptr
	physicalAvailable uintptr
	systemCache       uintptr
	kernelTotal       uintptr
	kernelPaged       uintptr
	kernelNonpaged    uintptr
	pageSize          uintptr
	handleCount       uint32
	processCount      uint32
	threadCount       uint32
}

type pageFileInformation struct {
	size      uint32
	reserved  uint32
	totalSize uintptr
	totalUsed uintptr
	peakUsage uintptr
}

type pageFileTotals struct {
	totalPages uint64
	usedPages  uint64
}

func addPageFile(totals *pageFileTotals, info *pageFileInformation, _ *uint16) uintptr {
	totals.totalPages += uint64(info.totalSize)
	totals.usedPages += uint64(info.totalUsed)
	return 1
}

func sampleMemory(_ context.Context, result *Snapshot) {
	info := performanceInformation{size: uint32(unsafe.Sizeof(performanceInformation{}))}
	ok, _, err := getPerformanceInfo.Call(uintptr(unsafe.Pointer(&info)), uintptr(info.size))
	if ok == 0 {
		result.warn("physical memory and commit counters unavailable: %v", err)
	} else {
		pageSize := uint64(info.pageSize)
		result.setRAM(uint64(info.physicalTotal)*pageSize, uint64(info.physicalAvailable)*pageSize)
		total, limit := uint64(info.commitTotal)*pageSize, uint64(info.commitLimit)*pageSize
		if limit == 0 || total > limit {
			result.warn("commit counters unavailable: invalid counters")
		} else {
			result.CommitTotalBytes, result.CommitLimitBytes = &total, &limit
		}
	}

	var totals pageFileTotals
	ok, _, err = enumPageFiles.Call(enumPageFilesCallback, uintptr(unsafe.Pointer(&totals)))
	if ok == 0 {
		result.warn("pagefile unavailable: %v", err)
	} else {
		pageSize := uint64(os.Getpagesize())
		result.setSwap(totals.totalPages*pageSize, totals.usedPages*pageSize)
	}
}

func sampleVolumes(ctx context.Context, result *Snapshot) {
	var volumeName [windows.MAX_PATH]uint16
	next, err := windows.FindFirstVolume(&volumeName[0], uint32(len(volumeName)))
	if err != nil {
		if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
			result.warn("storage enumeration unavailable: %v", err)
		}
		return
	}
	defer windows.FindVolumeClose(next)

	for range maxVolumeEntries {
		if err := ctx.Err(); err != nil {
			result.warn("storage sampling canceled: %v", err)
			return
		}
		if windows.GetDriveType(&volumeName[0]) == windows.DRIVE_FIXED {
			mount, err := windowsVolumeMount(&volumeName[0])
			if err != nil {
				result.warn("storage mount path unavailable: %v", err)
			} else if mount != "" {
				var total, free uint64
				err := windows.GetDiskFreeSpaceEx(&volumeName[0], &free, &total, nil)
				if err != nil {
					result.warn("storage counters unavailable for %q: %v", mount, err)
				} else {
					result.addVolume(mount, total, free)
				}
			}
		}
		if err := windows.FindNextVolume(next, &volumeName[0], uint32(len(volumeName))); err != nil {
			if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				result.warn("storage enumeration incomplete: %v", err)
			}
			return
		}
	}
	result.warn("storage enumeration limited to %d mounts", maxVolumeEntries)
}

func windowsVolumeMount(volumeName *uint16) (string, error) {
	const maxPathChars = 32768
	var initial [windows.MAX_PATH]uint16
	paths := initial[:]
	var needed uint32
	err := windows.GetVolumePathNamesForVolumeName(volumeName, &paths[0], uint32(len(paths)), &needed)
	if errors.Is(err, windows.ERROR_MORE_DATA) && needed > uint32(len(paths)) && needed <= maxPathChars {
		paths = make([]uint16, needed)
		err = windows.GetVolumePathNamesForVolumeName(volumeName, &paths[0], uint32(len(paths)), &needed)
	}
	if err != nil {
		return "", err
	}
	mount := ""
	start := 0
	for i, char := range paths[:min(int(needed), len(paths))] {
		if char != 0 {
			continue
		}
		if i == start {
			break
		}
		path := windows.UTF16ToString(paths[start:i])
		if mount == "" || compareMount(path, mount) < 0 {
			mount = path
		}
		start = i + 1
	}
	return mount, nil
}

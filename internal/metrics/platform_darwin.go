package metrics

import (
	"context"
	"slices"
	"strings"

	"github.com/shirou/gopsutil/v4/mem"
	"golang.org/x/sys/unix"
)

func swapUsage(ctx context.Context) (uint64, uint64, error) {
	usage, err := mem.SwapMemoryWithContext(ctx)
	if err != nil {
		return 0, 0, err
	}
	return usage.Total, usage.Used, nil
}

func sampleVolumes(ctx context.Context, result *Snapshot) {
	// MNT_NOWAIT only reads cached statistics and avoids waking remote mounts.
	count, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil {
		result.warn("storage enumeration unavailable: %v", err)
		return
	}
	if count == 0 {
		return
	}
	if count > maxVolumeEntries {
		result.warn("storage enumeration limited to %d mounts", maxVolumeEntries)
		count = maxVolumeEntries
	}
	stats := make([]unix.Statfs_t, count)
	count, err = unix.Getfsstat(stats, unix.MNT_NOWAIT)
	if err != nil {
		result.warn("storage enumeration unavailable: %v", err)
		return
	}

	type darwinVolume struct {
		Volume
		device string
	}
	volumes := make([]darwinVolume, 0, count)
	for i := range min(count, len(stats)) {
		stat := &stats[i]
		mount := unix.ByteSliceToString(stat.Mntonname[:])
		device := unix.ByteSliceToString(stat.Mntfromname[:])
		fsType := unix.ByteSliceToString(stat.Fstypename[:])
		if !localDarwinVolume(mount, device, stat.Flags) {
			continue
		}
		volumes = append(volumes, darwinVolume{
			Volume: Volume{
				Mount:      mount,
				TotalBytes: stat.Blocks * uint64(stat.Bsize),
				FreeBytes:  stat.Bavail * uint64(stat.Bsize),
			},
			device: darwinVolumeGroup(fsType, device),
		})
	}
	slices.SortStableFunc(volumes, func(a, b darwinVolume) int {
		return compareMount(a.Mount, b.Mount)
	})
	seen := make(map[string]bool)
	for _, volume := range volumes {
		if err := ctx.Err(); err != nil {
			result.warn("storage sampling canceled: %v", err)
			return
		}
		if seen[volume.device] {
			continue
		}
		result.addVolume(volume.Mount, volume.TotalBytes, volume.FreeBytes)
		seen[volume.device] = true
	}
}

func localDarwinVolume(mount, device string, flags uint32) bool {
	if flags&unix.MNT_LOCAL == 0 || !strings.HasPrefix(device, "/dev/disk") {
		return false
	}
	return mount == "/" || flags&(unix.MNT_DONTBROWSE|unix.MNT_AUTOMOUNTED|unix.MNT_RDONLY) == 0
}

func darwinVolumeGroup(fsType, device string) string {
	if number, ok := strings.CutPrefix(device, "/dev/disk"); ok && fsType == "apfs" {
		// APFS volumes and snapshots report shared capacity for their
		// synthesized container, such as disk3 for disk3s1s1 and disk3s5.
		container, _, _ := strings.Cut(number, "s")
		return "/dev/disk" + container
	}
	return device
}

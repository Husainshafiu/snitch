package metrics

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/shirou/gopsutil/v4/disk"
	"golang.org/x/sys/unix"
)

func swapUsage(_ context.Context) (uint64, uint64, error) {
	var info unix.Sysinfo_t
	if err := unix.Sysinfo(&info); err != nil {
		return 0, 0, err
	}
	if info.Unit == 0 || info.Freeswap > info.Totalswap {
		return 0, 0, fmt.Errorf("invalid kernel swap counters")
	}
	unit := uint64(info.Unit)
	return uint64(info.Totalswap) * unit, uint64(info.Totalswap-info.Freeswap) * unit, nil
}

func sampleVolumes(ctx context.Context, result *Snapshot) {
	partitions, err := disk.PartitionsWithContext(ctx, true)
	if err != nil {
		result.warn("storage enumeration unavailable: %v", err)
		return
	}
	sampleLinuxPartitions(ctx, result, partitions, disk.UsageWithContext)
}

func sampleLinuxPartitions(ctx context.Context, result *Snapshot, partitions []disk.PartitionStat, usageAt func(context.Context, string) (*disk.UsageStat, error)) {
	// Sort once so the root and top-level mounts win over nested aliases.
	slices.SortStableFunc(partitions, func(a, b disk.PartitionStat) int {
		// Prefer ordinary mounts, but keep a bind when it is the only
		// visible path to a device in the current mount namespace.
		if aBind, bBind := slices.Contains(a.Opts, "bind"), slices.Contains(b.Opts, "bind"); aBind != bBind {
			if aBind {
				return 1
			}
			return -1
		}
		return compareMount(a.Mountpoint, b.Mountpoint)
	})
	seenDevices := make(map[string]bool)
	seenMounts := make(map[string]bool)
	attempts := 0
	for _, partition := range partitions {
		if err := ctx.Err(); err != nil {
			result.warn("storage sampling canceled: %v", err)
			return
		}
		mount := partition.Mountpoint
		if !localLinuxPartition(partition) || seenMounts[mount] || seenDevices[partition.Device] {
			continue
		}
		if attempts == maxVolumeEntries {
			result.warn("storage enumeration limited to %d mounts", maxVolumeEntries)
			break
		}
		// Containers bind single files such as /etc/hosts from the host disk.
		if info, err := os.Stat(mount); err == nil && !info.IsDir() {
			continue
		}
		attempts++
		usage, err := usageAt(ctx, mount)
		if err != nil {
			result.warn("storage counters unavailable for %q: %v", mount, err)
			continue
		}
		result.addVolume(mount, usage.Total, usage.Free)
		seenDevices[partition.Device], seenMounts[mount] = true, true
	}
}

func localLinuxPartition(partition disk.PartitionStat) bool {
	if partition.Mountpoint == "/" && partition.Fstype == "overlay" {
		return true
	}
	if partition.Fstype == "zfs" {
		return !strings.Contains(partition.Device, "@")
	}
	if !strings.HasPrefix(partition.Device, "/dev/") {
		return false
	}
	switch partition.Fstype {
	case "squashfs", "erofs", "cramfs", "iso9660", "udf", "devtmpfs", "devpts", "fusectl", "nsfs", "nfs", "nfs4", "cifs", "smb3":
		return false
	case "fuseblk":
		// NTFS and similar filesystems backed by a local block device.
		return true
	}
	return !strings.HasPrefix(partition.Fstype, "fuse")
}

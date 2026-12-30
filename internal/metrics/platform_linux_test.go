package metrics

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shirou/gopsutil/v4/common"
	"github.com/shirou/gopsutil/v4/disk"
)

func TestLocalLinuxPartition(t *testing.T) {
	tests := []struct {
		partition disk.PartitionStat
		local     bool
	}{
		{disk.PartitionStat{Mountpoint: "/", Fstype: "overlay", Device: "overlay"}, true},
		{disk.PartitionStat{Mountpoint: "/home", Fstype: "ext4", Device: "/dev/sda2"}, true},
		{disk.PartitionStat{Mountpoint: "/data", Fstype: "zfs", Device: "tank/data"}, true},
		{disk.PartitionStat{Mountpoint: "/data", Fstype: "ext4", Device: "/dev/loop0", Opts: []string{"rw"}}, true},
		{disk.PartitionStat{Mountpoint: "/mnt/loop", Fstype: "ext4", Device: "/dev/loop1", Opts: []string{"ro"}}, true},
		{disk.PartitionStat{Mountpoint: "/snap/test", Fstype: "squashfs", Device: "/dev/loop2", Opts: []string{"ro"}}, false},
		{disk.PartitionStat{Mountpoint: "/mnt/image", Fstype: "erofs", Device: "/dev/loop3"}, false},
		{disk.PartitionStat{Mountpoint: "/mnt/image", Fstype: "cramfs", Device: "/dev/loop4"}, false},
		{disk.PartitionStat{Mountpoint: "/mnt/image", Fstype: "iso9660", Device: "/dev/loop5"}, false},
		{disk.PartitionStat{Mountpoint: "/run/test", Fstype: "tmpfs", Device: "tmpfs"}, false},
		{disk.PartitionStat{Mountpoint: "/mnt/news", Fstype: "fuse.sshfs", Device: "host:/"}, false},
		{disk.PartitionStat{Mountpoint: "/mnt/smb", Fstype: "cifs", Device: "//host/share"}, false},
		{disk.PartitionStat{Mountpoint: "/mnt/bind", Fstype: "ext4", Device: "/dev/sda2", Opts: []string{"rw", "bind"}}, true},
	}
	for _, test := range tests {
		if got := localLinuxPartition(test.partition); got != test.local {
			t.Errorf("%s (%s): got %t, want %t", test.partition.Mountpoint, test.partition.Fstype, got, test.local)
		}
	}
}

func TestSampleUsesLocalProcRoot(t *testing.T) {
	root := t.TempDir()
	mountInfo := filepath.Join(root, "mountinfo")
	t.Setenv("HOST_PROC", root)
	t.Setenv("HOST_PROC_MOUNTINFO", mountInfo)
	ctx := context.WithValue(t.Context(), common.EnvKey, common.EnvMap{
		common.HostProcEnvKey:    root,
		common.HostProcMountinfo: mountInfo,
	})
	collector := New()
	snapshot := collector.Sample(ctx)
	if !collector.hasCPU || !snapshot.RAMKnown {
		t.Fatalf("local CPU or RAM reading unavailable: %v", snapshot.Warnings)
	}
	for _, warning := range snapshot.Warnings {
		if strings.HasPrefix(warning, "storage enumeration unavailable") {
			t.Fatal(warning)
		}
	}
}

func TestSampleLinuxPartitionsFiltersBeforeApplyingLimit(t *testing.T) {
	const dataMount = "/srv/tenant/data"
	partitions := []disk.PartitionStat{
		{Mountpoint: "/a", Fstype: "ext4", Device: "/dev/loop0", Opts: []string{"bind"}},
		{Mountpoint: "/b", Fstype: "ext4", Device: "/dev/sdb", Opts: []string{"bind"}},
		{Mountpoint: dataMount, Fstype: "ext4", Device: "/dev/loop0", Opts: []string{"rw"}},
		{Mountpoint: "/", Fstype: "ext4", Device: "/dev/sda1"},
	}
	for i := range maxVolumeEntries {
		partitions = append(partitions,
			disk.PartitionStat{Mountpoint: fmt.Sprintf("/mnt/%03d", i), Fstype: "ext4", Device: "/dev/sda1"},
			disk.PartitionStat{Mountpoint: fmt.Sprintf("/run/%03d", i), Fstype: "tmpfs", Device: "tmpfs"},
		)
	}
	var sampled []string
	var snapshot Snapshot
	sampleLinuxPartitions(t.Context(), &snapshot, partitions, func(_ context.Context, mount string) (*disk.UsageStat, error) {
		sampled = append(sampled, mount)
		return &disk.UsageStat{Total: 100, Free: 20}, nil
	})
	if !slices.Equal(sampled, []string{"/", dataMount, "/b"}) {
		t.Fatalf("sampled mounts %v, want root, %s and bind-only /b", sampled, dataMount)
	}
	if len(snapshot.Warnings) != 0 {
		t.Fatalf("unexpected warnings %v", snapshot.Warnings)
	}
}

func TestSampleLinuxPartitionsBoundsUsageSampling(t *testing.T) {
	partitions := make([]disk.PartitionStat, maxVolumeEntries+1)
	for i := range partitions {
		partitions[i] = disk.PartitionStat{
			Mountpoint: fmt.Sprintf("/mnt/%03d", i),
			Fstype:     "ext4",
			Device:     fmt.Sprintf("/dev/sd%d", i),
		}
	}
	var snapshot Snapshot
	sampleLinuxPartitions(t.Context(), &snapshot, partitions, func(_ context.Context, _ string) (*disk.UsageStat, error) {
		return &disk.UsageStat{Total: 100, Free: 20}, nil
	})
	if len(snapshot.Volumes) != maxVolumeEntries {
		t.Fatalf("sampled %d mounts, want %d", len(snapshot.Volumes), maxVolumeEntries)
	}
	wantWarning := fmt.Sprintf("storage enumeration limited to %d mounts", maxVolumeEntries)
	if !slices.Equal(snapshot.Warnings, []string{wantWarning}) {
		t.Fatalf("got warnings %v, want %q", snapshot.Warnings, wantWarning)
	}
}

func TestSampleLinuxPartitionsSkipsFileMounts(t *testing.T) {
	directory := t.TempDir()
	file := filepath.Join(directory, "hosts")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	partitions := []disk.PartitionStat{
		{Mountpoint: file, Fstype: "ext4", Device: "/dev/vda1", Opts: []string{"bind"}},
		{Mountpoint: directory, Fstype: "ext4", Device: "/dev/vdb1"},
	}
	var snapshot Snapshot
	sampleLinuxPartitions(t.Context(), &snapshot, partitions, func(_ context.Context, _ string) (*disk.UsageStat, error) {
		return &disk.UsageStat{Total: 100, Free: 20}, nil
	})
	if len(snapshot.Volumes) != 1 || snapshot.Volumes[0].Mount != directory {
		t.Fatalf("got volumes %v, want only %s", snapshot.Volumes, directory)
	}
}

package metrics

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestDarwinVolumeGroups(t *testing.T) {
	if root, data := darwinVolumeGroup("apfs", "/dev/disk3s1s1"), darwinVolumeGroup("apfs", "/dev/disk3s5"); root != data {
		t.Fatalf("system snapshot and data volume should share a group: %s, %s", root, data)
	}
	if a, b := darwinVolumeGroup("hfs", "/dev/disk3s1"), darwinVolumeGroup("hfs", "/dev/disk3s2"); a == b {
		t.Fatal("non-APFS volumes should keep their own groups")
	}
	hidden := uint32(unix.MNT_LOCAL | unix.MNT_DONTBROWSE)
	if localDarwinVolume("/Volumes/Recovery", "/dev/disk3s3", hidden) {
		t.Fatal("hidden support volume should be excluded")
	}
	if !localDarwinVolume("/", "/dev/disk3s1s1", hidden) {
		t.Fatal("system volume should always be reported")
	}
}

func TestDarwinReadOnlyMounts(t *testing.T) {
	flags := uint32(unix.MNT_LOCAL | unix.MNT_RDONLY)
	if localDarwinVolume("/Volumes/Installer", "/dev/disk5s1", flags) {
		t.Fatal("read-only mounted installer should be excluded")
	}
	if !localDarwinVolume("/", "/dev/disk3s1s1", flags) {
		t.Fatal("read-only system volume should be reported")
	}
}

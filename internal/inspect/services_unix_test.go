//go:build linux || darwin

package inspect

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestSystemdServices(t *testing.T) {
	units := "app.service loaded active running Some description\nworker.service loaded failed failed\ncron.service loaded inactive dead\ngone.service not-found inactive dead\n"
	files := "app.service disabled enabled\nother.service enabled disabled\n"
	got, err := systemdServices(units, files)
	want := []Service{
		{Name: "app.service", State: "active", SubState: "running", UnitFileState: "disabled"},
		{Name: "worker.service", State: "failed", SubState: "failed"},
		{Name: "cron.service", State: "inactive", SubState: "dead"},
		{Name: "other.service", State: "unloaded", UnitFileState: "enabled"},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestLaunchdServices(t *testing.T) {
	got, err := launchdServices("system = {\n services = {\n 0 (pe) com.example.idle\n 34 - com.example.active\n }\n 1 - ignore.me\n}")
	want := []Service{{Name: "com.example.idle", State: "idle"}, {Name: "com.example.active", State: "running"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, err := launchdServices("services = {\n 42 - incomplete\n"); err == nil {
		t.Fatal("accepted incomplete system inventory")
	}
}

func TestOversizedInventory(t *testing.T) {
	_, err := systemdServices(strings.Repeat("app.service loaded active running\n", maxEntries+1), "")
	if !errors.Is(err, errTooLarge) {
		t.Fatalf("got %v", err)
	}
}

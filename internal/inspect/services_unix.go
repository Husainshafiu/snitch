//go:build linux || darwin

package inspect

import (
	"errors"
	"strconv"
	"strings"
)

func systemdServices(units, files string) ([]Service, error) {
	rows := make([]Service, 0)
	index := make(map[string]int)
	for line := range strings.Lines(units) {
		// UNIT LOAD ACTIVE SUB DESCRIPTION
		f := strings.Fields(line)
		if len(f) < 4 || !strings.HasSuffix(f[0], ".service") {
			continue
		}
		// Something refers to this unit, but it is not installed.
		if f[1] == "not-found" {
			continue
		}
		if len(rows) >= maxEntries {
			return nil, errTooLarge
		}
		index[f[0]] = len(rows)
		rows = append(rows, Service{Name: f[0], State: f[2], SubState: f[3]})
	}
	// An installed unit need not be loaded. Its enablement policy is
	// independent of its current runtime state.
	for line := range strings.Lines(files) {
		f := strings.Fields(line)
		if len(f) < 2 || !strings.HasSuffix(f[0], ".service") {
			continue
		}
		if i, ok := index[f[0]]; ok {
			rows[i].UnitFileState = f[1]
			continue
		}
		if len(rows) >= maxEntries {
			return nil, errTooLarge
		}
		rows = append(rows, Service{Name: f[0], State: "unloaded", UnitFileState: f[1]})
	}
	return rows, nil
}

func launchdServices(output string) ([]Service, error) {
	rows := make([]Service, 0)
	inServices := false
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if !inServices {
			inServices = line == "services = {"
			continue
		}
		if line == "}" {
			return rows, nil
		}
		// PID, last exit status, label. Idle on-demand jobs are normal.
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, err := strconv.ParseUint(f[0], 10, 32)
		if err != nil {
			continue
		}
		if len(rows) >= maxEntries {
			return nil, errTooLarge
		}
		state := "idle"
		if pid > 0 {
			state = "running"
		}
		rows = append(rows, Service{Name: strings.Join(f[2:], " "), State: state})
	}
	return nil, errors.New("launchctl did not return a system services section")
}

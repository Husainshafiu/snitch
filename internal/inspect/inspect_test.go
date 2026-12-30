package inspect

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestCanceledInventory(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Processes(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Processes returned %v", err)
	}
	if _, err := Services(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Services returned %v", err)
	}
}

func TestProcessSnapshot(t *testing.T) {
	rows, err := Processes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for i, p := range rows {
		if i > 0 && p.RSSBytes > rows[i-1].RSSBytes {
			t.Fatal("processes are not sorted by resident memory")
		}
		if p.PID == int32(os.Getpid()) {
			found = true
			if p.Name == "" || p.RSSUnavailable || p.RSSBytes == 0 {
				t.Fatal("expected a process name and resident memory for the test process")
			}
		}
	}
	if !found {
		t.Fatal("test process missing from inventory")
	}
}

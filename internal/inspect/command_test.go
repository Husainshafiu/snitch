package inspect

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCommandFailureKeepsTheReason(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	_, err = managerOutput(t.Context(), sh, "-c", "echo 'The specified query is invalid.' >&2; head -c 9000 /dev/zero | tr '\\0' x >&2; exit 87")
	if err == nil || strings.Contains(err.Error(), "query") {
		t.Fatalf("the error itself must not carry command output: %v", err)
	}
	if got := failure(err); !strings.HasPrefix(got, "The specified query is invalid. x") || len(got) > 210 {
		t.Fatalf("got %q", got)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err = managerOutput(ctx, sh, "-c", "exec sleep 5"); failure(err) != "it took too long" {
		t.Fatalf("got %v", err)
	}
}

func TestWindowsQueriesStayWithinTheConditionLimit(t *testing.T) {
	for _, item := range windowsIncidentFilters {
		query := windowsEventQuery(item.filter, time.Hour)
		if n := strings.Count(query, "="); n > 20 {
			t.Errorf("%s has %d conditions: %s", item.channel, n, query)
		}
		if strings.Count(query, "(") != strings.Count(query, ")") || strings.Count(query, "[") != strings.Count(query, "]") {
			t.Errorf("unbalanced query: %s", query)
		}
	}
}

func TestLargeOutputKeepsTheStart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	output, err := managerOutput(t.Context(), "/bin/sh", "-c", "echo newest; head -c 5000000 /dev/zero")
	if err != errTooLarge || !strings.HasPrefix(output, "newest\n") || len(output) != 4<<20 {
		t.Fatalf("%d bytes, %v", len(output), err)
	}
}

func TestHelperHoldingOutputDoesNotBlock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	// The helper keeps standard output open but not standard error.
	_, err := managerOutput(ctx, "/bin/sh", "-c", "sleep 5 2>/dev/null & wait")
	if err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("%v after %s", err, time.Since(start))
	}
}

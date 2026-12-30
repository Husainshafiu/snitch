package inspect

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// commandError keeps what a command said about its failure. Callers decide
// whether that is safe to show. Error itself leaves it out.
type commandError struct {
	error
	detail string
}

func (e commandError) Unwrap() error { return e.error }

// Only the fixed service-manager and log commands in the OS adapters reach here.
// Output over the limit is cut and returned with errTooLarge.
// Never inherit pager settings or include command output in an error.
func managerOutput(ctx context.Context, path string, args ...string) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	// Do not wait forever for a helper process that keeps the output open.
	cmd.WaitDelay = time.Second
	cmd.Env = []string{"LC_ALL=C", "SYSTEMD_COLORS=0"}
	if runtime.GOOS == "windows" {
		// Windows tools have no pager and may expect the standard variables.
		cmd.Env = os.Environ()
	}
	// Copied by exec rather than read here, so WaitDelay covers both streams.
	stdout, stderr := &headWriter{limit: 4 << 20, full: cancel}, &headWriter{limit: 2048}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	switch {
	case stdout.cut:
		return stdout.String(), errTooLarge
	case ctx.Err() != nil:
		return "", ctx.Err()
	case err != nil:
		return "", commandError{err, clean(decodeUTF16(stderr.String()), 200)}
	}
	return stdout.String(), nil
}

// headWriter keeps the start of its input and discards the rest.
type headWriter struct {
	strings.Builder
	limit int
	cut   bool
	full  func() // Optional, called when something is discarded.
}

func (w *headWriter) Write(p []byte) (int, error) {
	room := w.limit - w.Len()
	w.Builder.Write(p[:min(len(p), room)])
	if len(p) > room {
		w.cut = true
		if w.full != nil {
			w.full()
		}
	}
	return len(p), nil
}

// failure explains why a command failed in words fit for the server.
func failure(err error) string {
	var command commandError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "it took too long"
	case errors.Is(err, errTooLarge):
		return "the result was too large"
	case errors.As(err, &command) && command.detail != "":
		return strings.TrimRight(redact(command.detail), ".")
	}
	return clean(err.Error(), 200)
}

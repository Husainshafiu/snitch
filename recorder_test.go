package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Husainshafiu/vm-watcher/internal/metrics"
)

func TestSamplesSurviveUnusableHistory(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "data")
	if err := os.WriteFile(blocker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	// The data directory is a file for now, so the database cannot open.
	samples := &recorder{path: filepath.Join(blocker, "samples.db")}
	defer samples.Close()
	ctx := t.Context()
	for want := int64(1); want <= 2; want++ {
		if err := samples.record(ctx, time.Now(), metrics.Snapshot{Hostname: "vm"}); err == nil {
			t.Fatal("a history failure went unreported")
		}
		latest, err := samples.Latest(ctx)
		if err != nil || latest.Seq != want || !strings.Contains(string(latest.Data), "history could not be saved") {
			t.Fatalf("got %+v, %v", latest, err)
		}
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if err := samples.record(ctx, time.Now(), metrics.Snapshot{Hostname: "vm"}); err != nil {
		t.Fatal(err)
	}
	latest, _ := samples.Latest(ctx)
	rows, err := samples.store.After(ctx, 0, 10)
	if err != nil || latest.Seq != 3 || len(rows) != 1 || rows[0].Seq != 3 || strings.Contains(string(latest.Data), "could not be saved") {
		t.Fatalf("got %+v, %+v, %v", latest, rows, err)
	}
}

func TestLatestBeforeAnySample(t *testing.T) {
	if _, err := (&recorder{}).Latest(context.Background()); err == nil {
		t.Fatal("invented a sample")
	}
}

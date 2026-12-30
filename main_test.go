package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/Husainshafiu/vm-watcher/internal/history"
	"github.com/Husainshafiu/vm-watcher/internal/link"
)

func TestRecordOffline(t *testing.T) {
	dir := t.TempDir()
	store, err := history.Open(filepath.Join(dir, "samples.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	key := filepath.Join(dir, "key")
	if _, err := link.Keygen(key); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.NotFoundHandler())
	addr := server.Listener.Addr().String()
	server.Close()
	client, err := link.New("wss://"+addr+"/api/vm/v1", key)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, &recorder{store: store}, client, 200*time.Millisecond) }()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			t.Fatalf("agent stopped prematurely: %v", err)
		case <-ticker.C:
			rows, err := store.After(ctx, 0, 3)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) >= 2 {
				cancel()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				return
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func TestVersion(t *testing.T) {
	if err := execute(t.Context(), []string{"version"}); err != nil {
		t.Fatal(err)
	}
	if err := execute(t.Context(), []string{"version", "extra"}); err == nil {
		t.Fatal("accepted an extra argument")
	}
}

package link

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Husainshafiu/vm-watcher/internal/history"
	"github.com/Husainshafiu/vm-watcher/internal/inspect"
	"github.com/Husainshafiu/vm-watcher/internal/metrics"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestPull(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token")
	digest, err := Keygen(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Keygen(path); err == nil {
		t.Fatal("overwrote existing key")
	}
	store, err := history.Open(filepath.Join(dir, "samples.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	const data = `{"hostname":"test"}`
	if _, err := store.Append(ctx, time.Now(), []byte(data)); err != nil {
		t.Fatal(err)
	}
	completed := make(chan error, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("CF-Access-Client-Id") != "test-id" || r.Header.Get("CF-Access-Client-Secret") != "test-secret" {
			completed <- fmt.Errorf("missing Access credentials")
			return
		}
		auth := r.Header.Get("Authorization")
		token, ok := strings.CutPrefix(auth, "Bearer ")
		if !ok || fmt.Sprintf("%x", sha256.Sum256([]byte(token))) != digest {
			completed <- fmt.Errorf("incorrect authorization")
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			completed <- err
			return
		}
		defer conn.CloseNow()
		if err := conn.Write(ctx, websocket.MessageText, []byte("latest")); err != nil {
			completed <- err
			return
		}
		var record struct {
			history.Record
			Inspections []string
		}
		if err := wsjson.Read(ctx, conn, &record); err != nil {
			completed <- err
			return
		}
		if record.Seq != 1 || string(record.Data) != data {
			completed <- fmt.Errorf("bad reply: %+v", record)
			return
		}
		if !slices.Equal(record.Inspections, inspect.Kinds) {
			completed <- fmt.Errorf("inspections not advertised: %v", record.Inspections)
			return
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte("host")); err != nil {
			completed <- err
			return
		}
		var report inspect.Report
		if err := wsjson.Read(ctx, conn, &report); err != nil {
			completed <- err
			return
		}
		if report.Kind != "host" || report.Host == nil || report.Host.CPUs < 1 {
			completed <- fmt.Errorf("bad inspection: %+v", report)
			return
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte("unsupported")); err != nil {
			completed <- err
			return
		}
		if _, _, err = conn.Read(ctx); err == nil {
			completed <- fmt.Errorf("accepted unsupported request")
			return
		}
		completed <- nil
	}))
	defer server.Close()
	client, err := New("wss"+strings.TrimPrefix(server.URL, "https")+"/api/vm/v1", path)
	if err != nil {
		t.Fatal(err)
	}
	access := filepath.Join(dir, "access")
	if err := os.WriteFile(access, []byte("test-id\r\ntest-secret\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := client.SetAccessFile(access); err != nil {
		t.Fatal(err)
	}
	client.httpClient.Transport = server.Client().Transport
	if err := client.session(ctx, store); err == nil || err.Error() != "unexpected request" {
		t.Errorf("session: %v", err)
	}
	select {
	case err := <-completed:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestLargeSnapshot(t *testing.T) {
	sample := metrics.Snapshot{Hostname: "host", RAMKnown: true, RAMTotalBytes: 100}
	sample.Volumes = []metrics.Volume{{Mount: "/", TotalBytes: 100, FreeBytes: 65}, {Mount: strings.Repeat("x", 65536), TotalBytes: 100, FreeBytes: 1}}
	data, err := json.Marshal(sample)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := encode(history.Record{Seq: 17, At: time.Now(), Data: data})
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Seq  int64
		Data metrics.Snapshot
	}
	if err := json.Unmarshal(reply, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(reply) > 65536 || decoded.Seq != 17 || decoded.Data.RAMTotalBytes != 100 || len(decoded.Data.Warnings) == 0 || len(decoded.Data.Volumes) != 2 || decoded.Data.Volumes[1].FreeBytes != 1 || decoded.Data.Volumes[1].TotalBytes != 100 {
		t.Fatal("large snapshot lost readings or exceeded the message limit")
	}
}

func TestConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if _, err := Keygen(path); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"ws://host", "https://host", "wss://token@host", "wss://host?k=test", "wss:///path", "wss://host:0", "wss://host:99999"} {
		if _, err := New(s, path); err == nil {
			t.Error("accepted", s)
		}
	}
	if err := os.WriteFile(path, []byte("not a token"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := New("wss://host", path); err == nil {
		t.Error("accepted malformed key")
	}
}

func TestAccessFileAndRedirect(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token")
	if _, err := Keygen(path); err != nil {
		t.Fatal(err)
	}
	destination := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("credentials followed a redirect") }))
	defer destination.Close()
	server := httptest.NewTLSServer(http.RedirectHandler(destination.URL, http.StatusFound))
	defer server.Close()
	client, err := New("wss"+strings.TrimPrefix(server.URL, "https"), path)
	if err != nil {
		t.Fatal(err)
	}
	client.httpClient.Transport = server.Client().Transport
	access := filepath.Join(dir, "access")
	for _, raw := range []string{"one", "id\n", "id\nsecret\nextra", "id\nsec\rret", "id\nsec ret"} {
		if err := os.WriteFile(access, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if client.SetAccessFile(access) == nil {
			t.Fatal("accepted malformed credentials")
		}
	}
	if err := os.WriteFile(access, []byte("id\nsecret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := client.SetAccessFile(access); err != nil {
		t.Fatal(err)
	}
	if err := client.session(t.Context(), nil); err == nil || err.Error() != "HTTP 302" {
		t.Fatalf("unexpected redirect result: %v", err)
	}
}

func TestLargeSnapshotKeepsHistoryWarning(t *testing.T) {
	sample := metrics.Snapshot{Warnings: []string{history.UnsavedWarning}, Volumes: []metrics.Volume{{Mount: strings.Repeat("x", 65536), TotalBytes: 1}}}
	data, err := json.Marshal(sample)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := encode(history.Record{Seq: 1, At: time.Now(), Data: data})
	if err != nil || !strings.Contains(string(reply), history.UnsavedWarning) || strings.Contains(string(reply), "See local history") {
		t.Fatalf("%.200s, %v", reply, err)
	}
}

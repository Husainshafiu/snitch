package link

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Husainshafiu/vm-watcher/internal/history"
	"github.com/coder/websocket"
)

type fixedSource struct{}

func (fixedSource) Latest(context.Context) (history.Record, error) {
	return history.Record{Seq: 1, At: time.Now(), Data: []byte(`{}`)}, nil
}

// serve runs one session against a server that behaves as given.
func serve(t *testing.T, behave http.HandlerFunc) error {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	if _, err := Keygen(token); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(behave)
	defer server.Close()
	client, err := New("wss"+strings.TrimPrefix(server.URL, "https"), token)
	if err != nil {
		t.Fatal(err)
	}
	client.httpClient.Transport = server.Client().Transport
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	return client.session(ctx, fixedSource{})
}

func TestLogsNeverRepeatServerText(t *testing.T) {
	var token string
	for name, behave := range map[string]http.HandlerFunc{
		"close reason": func(w http.ResponseWriter, r *http.Request) {
			token = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if conn, err := websocket.Accept(w, r, nil); err == nil {
				conn.Close(websocket.StatusPolicyViolation, token)
			}
		},
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			token = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			w.Header().Set("Location", "http://%zz"+token+strings.Repeat("x", 100000))
			w.WriteHeader(http.StatusFound)
		},
	} {
		err := serve(t, behave)
		if text := describe(err); err == nil || token == "" || strings.Contains(text, token) || len(text) > 250 {
			t.Errorf("%s: %.300s", name, text)
		}
	}
}

func TestPingsDuringAnInspection(t *testing.T) {
	var slowest time.Duration
	answered := 0
	serve(t, func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(1 << 20)
		ctx := r.Context()
		// Measuring CPU use takes at least a second.
		if err := conn.Write(ctx, websocket.MessageText, []byte("processes")); err != nil {
			t.Error(err)
			return
		}
		done := make(chan struct{})
		go func() { defer close(done); conn.Read(ctx) }()
		for range 3 {
			start := time.Now()
			if err := conn.Ping(ctx); err != nil {
				t.Error(err)
				return
			}
			slowest = max(slowest, time.Since(start))
			answered++
		}
		<-done
	})
	if answered != 3 || slowest > 700*time.Millisecond {
		t.Fatalf("%d pings answered, slowest %s", answered, slowest)
	}
}

func TestPingFloodIsSlowed(t *testing.T) {
	answered := 0
	serve(t, func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		ctx, cancel := context.WithTimeout(conn.CloseRead(r.Context()), time.Second)
		defer cancel()
		for conn.Ping(ctx) == nil {
			answered++
		}
	})
	if answered < 2 || answered > 15 {
		t.Fatalf("answered %d pings in a second", answered)
	}
}

func TestByteOrderMarkInCredentialFiles(t *testing.T) {
	dir := t.TempDir()
	token, access := filepath.Join(dir, "token"), filepath.Join(dir, "access")
	for path, contents := range map[string]string{token: strings.Repeat("ab", 32) + "\r\n", access: "id\r\nsecret\r\n"} {
		if err := os.WriteFile(path, []byte("\uFEFF"+contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	client, err := New("wss://host", token)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetAccessFile(access); err != nil || client.headers.Get("CF-Access-Client-Id") != "id" {
		t.Fatal(err)
	}
}

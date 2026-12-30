// Package link lets a server pull read-only snapshots and inspections through an outbound socket.
package link

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	randv2 "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Husainshafiu/vm-watcher/internal/history"
	"github.com/Husainshafiu/vm-watcher/internal/inspect"
	"github.com/Husainshafiu/vm-watcher/internal/metrics"
	"github.com/coder/websocket"
)

func Keygen(path string) (string, error) {
	var raw [32]byte
	rand.Read(raw[:])
	key := hex.EncodeToString(raw[:])
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(key + "\n")
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(key))), nil
}

type Client struct {
	endpoint   string
	headers    http.Header
	httpClient *http.Client
}

func New(endpoint, keyFile string) (*Client, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "wss" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("use a wss:// server URL without credentials, query or fragment")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, errors.New("invalid server port")
		}
	}
	b, err := privateFile(keyFile, 128)
	if err != nil {
		return nil, err
	}
	key := strings.TrimSpace(withoutBOM(b))
	if _, err := hex.DecodeString(key); len(key) != 64 || err != nil {
		return nil, errors.New("invalid token file")
	}
	return &Client{
		endpoint:   endpoint,
		headers:    http.Header{"Authorization": {"Bearer " + key}},
		httpClient: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

func privateFile(keyFile string, limit int64) ([]byte, error) {
	// Opening a named pipe would wait for a writer.
	if info, err := os.Stat(keyFile); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, errors.New("the token file is not a regular file")
	}
	// Check and read the same open file, so it cannot be swapped in between.
	file, err := os.Open(keyFile)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return nil, errors.New("use a private token file (chmod 600 on Unix)")
	}
	if shared, err := sharedByACL(file); err != nil {
		return nil, fmt.Errorf("check the access control list of the token file: %w", err)
	} else if shared {
		return nil, errors.New("an access control list lets other users read the token file. Remove it with chmod -N")
	}
	b, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = errors.New("the token file is too large")
	}
	return b, err
}

// Windows PowerShell can start a text file with a byte order mark.
func withoutBOM(b []byte) string {
	return strings.TrimPrefix(string(b), "\uFEFF")
}

// SetAccessFile adds Cloudflare Access service credentials to the initial
// WebSocket handshake. The server still verifies its own bearer credential.
func (c *Client) SetAccessFile(path string) error {
	raw, err := privateFile(path, 4096)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(withoutBOM(raw), "\r\n", "\n"), "\n"), "\n")
	valid := func(s string) bool {
		return s != "" && strings.IndexFunc(s, func(r rune) bool { return r < '!' || r > '~' }) < 0
	}
	if len(lines) != 2 || !valid(lines[0]) || !valid(lines[1]) {
		return errors.New("access file requires a client ID and secret on separate lines")
	}
	c.headers.Set("CF-Access-Client-Id", lines[0])
	c.headers.Set("CF-Access-Client-Secret", lines[1])
	return nil
}

// Source provides the newest sample.
type Source interface {
	Latest(context.Context) (history.Record, error)
}

func (c *Client) Run(ctx context.Context, source Source) {
	delay := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := c.session(ctx, source)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			delay = time.Second
		}
		wait := delay + randv2.N(delay/2)
		log.Printf("server disconnected (%s), retrying in %s", describe(err), wait.Round(time.Millisecond))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		delay = min(2*delay, 40*time.Second)
	}
}

// localError is one this program wrote, so its text is safe to log.
type localError struct{ error }

func (e localError) Unwrap() error { return e.error }

// describe explains a lost connection without repeating text the server chose.
// That text could contain the token or fill the log.
func describe(err error) string {
	var local localError
	var unknown x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var dns *net.DNSError
	var network *net.OpError
	switch {
	case errors.As(err, &local):
		return local.Error()
	case websocket.CloseStatus(err) != -1:
		return fmt.Sprintf("closed by the server with status %d", websocket.CloseStatus(err))
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.As(err, &unknown):
		return "the server certificate is from an unknown authority"
	case errors.As(err, &hostname):
		return "the server certificate is for another hostname"
	case errors.As(err, &invalid):
		return "the server certificate is expired or invalid"
	case errors.As(err, &dns):
		return "the server hostname could not be resolved"
	case errors.As(err, &network):
		text := network.Error()
		return strings.ToValidUTF8(text[:min(len(text), 200)], "?")
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "the connection ended"
	}
	return "the connection failed"
}

// pingGap limits how fast pings are answered. A server that floods them
// would otherwise keep a CPU busy.
const pingGap = 100 * time.Millisecond

func (c *Client) session(ctx context.Context, source Source) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var lastPing time.Time
	dial, cancel := context.WithTimeout(ctx, 10*time.Second)
	socket, resp, err := websocket.Dial(dial, c.endpoint, &websocket.DialOptions{
		HTTPClient: c.httpClient,
		HTTPHeader: c.headers.Clone(),
		// Runs on the reading goroutine, so waiting here also slows reading.
		OnPingReceived: func(ctx context.Context, _ []byte) bool {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(time.Until(lastPing.Add(pingGap))):
			}
			lastPing = time.Now()
			return true
		},
	})
	cancel()
	if err != nil {
		if resp != nil {
			return localError{fmt.Errorf("HTTP %d", resp.StatusCode)}
		}
		return err
	}
	defer socket.CloseNow()
	socket.SetReadLimit(128)
	log.Print("server connected")
	// Read all the time, so pings are answered while an inspection runs and a
	// lost connection stops it.
	requests := make(chan string)
	lost := make(chan error, 1)
	go func() {
		defer stop()
		for {
			kind, payload, err := socket.Read(ctx)
			if err == nil && (kind != websocket.MessageText || string(payload) != "latest" && !slices.Contains(inspect.Kinds, string(payload))) {
				err = localError{errors.New("unexpected request")}
			}
			if err != nil {
				lost <- err
				return
			}
			select {
			case requests <- string(payload):
			case <-ctx.Done():
				lost <- ctx.Err()
				return
			}
		}
	}()
	ended := func(err error) error {
		select {
		case reason := <-lost:
			return reason
		default:
			return err
		}
	}
	for {
		var request string
		select {
		case request = <-requests:
		case <-ctx.Done():
			return ended(ctx.Err())
		case <-time.After(time.Minute):
			return localError{errors.New("no request for a minute")}
		}
		// Inspections limit themselves to 10 seconds. Servers should wait 20.
		write, cancel := context.WithTimeout(ctx, 18*time.Second)
		var reply []byte
		if request == "latest" {
			var record history.Record
			if record, err = source.Latest(write); err == nil {
				reply, err = encode(record)
			}
			if err != nil {
				err = localError{err}
			}
		} else {
			reply, err = inspect.Encode(write, request)
		}
		if err == nil {
			err = socket.Write(write, websocket.MessageText, reply)
		}
		cancel()
		if err != nil {
			return ended(err)
		}
		// Cap read load even if a peer sends requests continuously.
		select {
		case <-ctx.Done():
			return ended(ctx.Err())
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// Keep oversized paths or OS warnings local rather than repeatedly disconnecting
// from the server. The original snapshot stays intact in SQLite.
func encode(record history.Record) ([]byte, error) {
	const maxMessage = 64 << 10
	message := struct {
		history.Record
		SentAt time.Time `json:"sentAt"`
		// A server only sends inspections an agent advertises.
		Inspections []string `json:"inspections"`
	}{record, time.Now().UTC(), inspect.Kinds}
	payload, err := json.Marshal(message)
	if err != nil || len(payload) <= maxMessage {
		return payload, err
	}
	var sample metrics.Snapshot
	if err := json.Unmarshal(record.Data, &sample); err != nil {
		return nil, err
	}
	if slices.Contains(sample.Warnings, history.UnsavedWarning) {
		sample.Warnings = []string{history.UnsavedWarning, "Some details omitted to fit the server message limit."}
	} else {
		sample.Warnings = []string{"Some details omitted to fit the server message limit. See local history."}
	}
	// Keep every capacity counter. At most 32 labels of 240 bytes each
	// fit even if every byte needs six-byte JSON escaping.
	for i := range sample.Volumes {
		v := &sample.Volumes[i]
		if len(v.Mount) > 240 {
			v.Mount = fmt.Sprintf("%s… [%d]", strings.ToValidUTF8(v.Mount[:224], "?"), i+1)
		}
	}
	message.Data, err = json.Marshal(sample)
	if err != nil {
		return nil, err
	}
	payload, err = json.Marshal(message)
	if len(payload) > maxMessage {
		return nil, errors.New("snapshot exceeds server limit")
	}
	return payload, err
}

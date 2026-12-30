// VM Watcher is a read-only host monitor. It never listens on a network port.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Husainshafiu/vm-watcher/internal/history"
	"github.com/Husainshafiu/vm-watcher/internal/inspect"
	"github.com/Husainshafiu/vm-watcher/internal/link"
	"github.com/Husainshafiu/vm-watcher/internal/metrics"
)

// version is set by the release build.
var version = "dev"

const usage = `VM Watcher
  vmwatcher snapshot                     Measure this host once
  vmwatcher processes | services         Inspect local inventory
  vmwatcher host | events                Show uptime and load, or recent crashes and errors
  vmwatcher keygen FILE                  Create a private token and print its digest
  vmwatcher run [-dir DIR] [-url wss://HOST/api/vm/v1 -token-file FILE [-access-file FILE]]
                                        Sample every 15s, optionally connect to a server
  vmwatcher history [-dir DIR] [-after SEQ] [-limit N]
                                        Read local samples in sequence order
  vmwatcher install [-access-file FILE] HOST[:PORT]
                                        Windows: install as a service, with the token on standard input
  vmwatcher uninstall                    Windows: remove the service, its token and its history
  vmwatcher version                      Print the version`

func main() {
	if service, err := runAsService(func(ctx context.Context) error { return execute(ctx, os.Args[1:]) }); service || err != nil {
		if err != nil {
			log.Fatal(err)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := execute(ctx, os.Args[1:]); err != nil && !errors.Is(err, context.Canceled) {
		log.Print(err)
		if log.Writer() != os.Stderr {
			// With -log-file the reason would otherwise be only in the file.
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}

func output(data any, err error) error {
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(data)
}

func execute(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Println(usage)
		return nil
	}
	switch args[0] {
	case "help", "--help", "-h":
		fmt.Println(usage)
		return nil
	case "version", "--version":
		if len(args) != 1 {
			return errors.New(usage)
		}
		fmt.Println(version)
		return nil
	case "snapshot", "processes", "services", "host", "events":
		if len(args) != 1 {
			return errors.New(usage)
		}
		once, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		switch args[0] {
		case "processes":
			return output(inspect.Processes(once))
		case "services":
			return output(inspect.Services(once))
		case "host":
			return output(inspect.HostInfo(once))
		case "events":
			return output(inspect.SystemEvents(once))
		}
		collector := metrics.New()
		collector.Sample(once)
		select {
		case <-time.After(time.Second):
		case <-once.Done():
			return once.Err()
		}
		return output(collector.Sample(once), nil)
	case "keygen":
		if len(args) != 2 {
			return errors.New(usage)
		}
		digest, err := link.Keygen(args[1])
		if err != nil {
			return err
		}
		fmt.Println(digest)
		return nil
	case "install":
		return install(args[1:])
	case "uninstall":
		if len(args) != 1 {
			return errors.New(usage)
		}
		return uninstall()
	case "run", "history":
		flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
		dir := flags.String("dir", "", "data directory (default: user config directory/vmwatcher)")
		var after int64
		var limit int
		var endpoint, token, access, logFile string
		if args[0] == "run" {
			flags.StringVar(&endpoint, "url", "", "server WSS endpoint")
			flags.StringVar(&access, "access-file", "", "optional private Cloudflare Access ID and secret file")
			flags.StringVar(&token, "token-file", "", "private agent credential file")
			flags.StringVar(&logFile, "log-file", "", "write messages to this file, which starts over at 1 MiB")
		} else {
			flags.Int64Var(&after, "after", 0, "exclusive sequence cursor")
			flags.IntVar(&limit, "limit", 20, "number of samples (1-200)")
		}
		if err := flags.Parse(args[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if flags.NArg() != 0 {
			return errors.New(usage)
		}
		if logFile != "" {
			output, err := openLog(logFile, 1<<20)
			if err != nil {
				return err
			}
			log.SetOutput(output)
		}
		if *dir == "" {
			base, err := os.UserConfigDir()
			if err != nil {
				return err
			}
			*dir = filepath.Join(base, "vmwatcher")
		}
		var client *link.Client
		if endpoint != "" || token != "" || access != "" {
			if endpoint == "" || token == "" {
				return errors.New("-url and -token-file must be provided together")
			}
			var err error
			client, err = link.New(endpoint, token)
			if err != nil {
				return err
			}
			if access != "" {
				if err := client.SetAccessFile(access); err != nil {
					return err
				}
			}
		}
		path := filepath.Join(*dir, "samples.db")
		if args[0] == "history" {
			if after < 0 || limit < 1 || limit > 200 {
				return errors.New("use -after >= 0 and -limit between 1 and 200")
			}
			reader, err := history.OpenReader(path)
			if err != nil {
				return err
			}
			defer reader.Close()
			return output(reader.After(ctx, after, limit))
		}
		samples := &recorder{path: path}
		defer samples.Close()
		log.Printf("recording to %s", path)
		return run(ctx, samples, client, 15*time.Second)
	default:
		return errors.New(usage)
	}
}

// onReady runs after the first sample. The Windows service reports itself as
// running only then.
var onReady = func() {}

func run(ctx context.Context, samples *recorder, client *link.Client, interval time.Duration) error {
	collector := metrics.New()
	sample := func() error {
		deadline, cancel := context.WithTimeout(ctx, interval)
		defer cancel()
		at := time.Now().UTC()
		err := samples.record(ctx, at, collector.Sample(deadline))
		if ctx.Err() == nil {
			samples.logProblem(err)
		}
		return err
	}
	// Without a server, history is the only output. With one, live readings
	// matter most when the disk is full.
	if err := sample(); err != nil && client == nil {
		return err
	}
	onReady()
	if client != nil {
		done := make(chan struct{})
		go func() { defer close(done); client.Run(ctx, samples) }()
		defer func() { <-done }()
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			sample()
		}
	}
}

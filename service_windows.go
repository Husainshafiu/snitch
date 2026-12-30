package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/Husainshafiu/vm-watcher/internal/link"
)

const (
	serviceName = "vmwatcher"
	// A virtual account that exists only for this service. It has no password
	// and no administrator rights.
	serviceAccount = `NT SERVICE\` + serviceName
)

// runAsService reports whether the Service Control Manager started this process.
func runAsService(work func(context.Context) error) (bool, error) {
	service, err := svc.IsWindowsService()
	if err != nil || !service {
		return false, err
	}
	return true, svc.Run(serviceName, handler(work))
}

type handler func(context.Context) error

func (work handler) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	const accepts = svc.AcceptStop | svc.AcceptShutdown
	// Report running only once the first sample is taken, so a failure before
	// that is never announced as a working service.
	status <- svc.Status{State: svc.StartPending, WaitHint: 60000}
	ready := make(chan struct{})
	onReady = func() { close(ready) }
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan error, 1)
	go func() { done <- work(ctx) }()
	for {
		select {
		case <-ready:
			ready = nil
			status <- svc.Status{State: svc.Running, Accepts: accepts}
		case err := <-done:
			if err != nil && ctx.Err() == nil {
				log.Print(err)
				// Windows restarts a service that ends without reporting that it
				// stopped. For one that reports an error, that can need a reboot.
				os.Exit(1)
			}
			return false, 0
		case request := <-requests:
			switch request.Cmd {
			case svc.Interrogate:
				status <- request.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending, WaitHint: 20000}
				stop()
			}
		}
	}
}

func installPaths() (program, data string, err error) {
	if program, err = windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0); err != nil {
		return "", "", err
	}
	if data, err = windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0); err != nil {
		return "", "", err
	}
	return filepath.Join(program, "VM Watcher"), filepath.Join(data, "vmwatcher"), nil
}

func requireAdministrator() error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("open PowerShell with Run as administrator, then try again")
	}
	return nil
}

func install(args []string) (err error) {
	flags := flag.NewFlagSet("install", flag.ContinueOnError)
	access := flags.String("access-file", "", "optional Cloudflare Access ID and secret file")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 1 || !hostPattern.MatchString(flags.Arg(0)) {
		return errors.New("usage: Get-Content .\\agent.token | .\\vmwatcher.exe install [-access-file FILE] watcher.example.com[:port]")
	}
	if err := requireAdministrator(); err != nil {
		return err
	}
	if info, err := os.Stdin.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
		return errors.New("pass the token on standard input: Get-Content .\\agent.token | .\\vmwatcher.exe install " + flags.Arg(0))
	}
	token, err := readToken(os.Stdin)
	if err != nil {
		return err
	}
	programDir, dataDir, err := installPaths()
	if err != nil {
		return err
	}
	for _, path := range []string{programDir, dataDir} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s already exists. Run uninstall first to start over. No changes made", path)
		}
	}

	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer manager.Disconnect()

	// Deferred before the rollback, which still needs the service handle.
	var service *mgr.Service
	defer func() {
		if service != nil {
			service.Close()
		}
	}()
	// Undo in reverse order if any step fails. Stop at the first problem, so a
	// service that is still registered keeps its files.
	var undo []func() error
	defer func() {
		if err == nil {
			return
		}
		for i := len(undo) - 1; i >= 0; i-- {
			if e := undo[i](); e != nil {
				fmt.Fprintln(os.Stderr, "Cleanup stopped, some files remain. Run uninstall to try again:", e)
				return
			}
		}
	}()

	if err := os.Mkdir(programDir, 0755); err != nil {
		return err
	}
	undo = append(undo, func() error { return removeOwned(programDir, programFiles) })
	program := filepath.Join(programDir, "vmwatcher.exe")
	source, err := os.Executable()
	if err != nil {
		return err
	}
	if err := copyFile(source, program); err != nil {
		return err
	}

	tokenFile := filepath.Join(dataDir, "agent.token")
	endpoint := "wss://" + flags.Arg(0) + "/api/vm/v1"
	command := []string{"run", "-dir", dataDir, "-log-file", filepath.Join(dataDir, "agent.log"), "-url", endpoint, "-token-file", tokenFile}
	accessFile := filepath.Join(dataDir, "cloudflare.token")
	if *access != "" {
		command = append(command, "-access-file", accessFile)
	}
	service, err = manager.CreateService(serviceName, program, mgr.Config{
		DisplayName:      "VM Watcher",
		Description:      "Read-only monitoring agent.",
		StartType:        mgr.StartAutomatic,
		DelayedAutoStart: true,
		ServiceStartName: serviceAccount,
		SidType:          windows.SERVICE_SID_TYPE_UNRESTRICTED,
	}, command...)
	if err != nil {
		return err
	}
	undo = append(undo, func() error { return stopAndDelete(service) })
	restart := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: 10 * time.Second}
	if err := service.SetRecoveryActions([]mgr.RecoveryAction{restart, restart, restart}, 86400); err != nil {
		return err
	}
	if err := service.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		return err
	}

	// The account exists once the service does.
	if err := makePrivateDir(dataDir); err != nil {
		return err
	}
	// Before the last step, which stops the service and so closes its files.
	undo = slices.Insert(undo, len(undo)-1, func() error { return removeOwned(dataDir, dataFiles) })
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0600); err != nil {
		return err
	}
	if *access != "" {
		raw, err := readAccessFile(*access)
		if err != nil {
			return err
		}
		if err := os.WriteFile(accessFile, raw, 0600); err != nil {
			return err
		}
	}
	// Reports bad input here instead of in the service log.
	client, err := link.New(endpoint, tokenFile)
	if err != nil {
		return err
	}
	if *access != "" {
		if err := client.SetAccessFile(accessFile); err != nil {
			return err
		}
	}

	if err := service.Start(); err != nil {
		return err
	}
	var state svc.Status
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(250 * time.Millisecond) {
		if state, err = service.Query(); err != nil {
			return err
		}
		if state.State != svc.StartPending || time.Now().After(deadline) {
			break
		}
	}
	if state.State != svc.Running {
		detail, _ := os.ReadFile(filepath.Join(dataDir, "agent.log"))
		return fmt.Errorf("the service did not start\n%s", detail)
	}
	fmt.Println("VM Watcher is installed and running. The log shows when it connects to the server.")
	fmt.Println("Log:", filepath.Join(dataDir, "agent.log"))
	return nil
}

func uninstall() error {
	if err := requireAdministrator(); err != nil {
		return err
	}
	programDir, dataDir, err := installPaths()
	if err != nil {
		return err
	}
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer manager.Disconnect()
	service, err := manager.OpenService(serviceName)
	if err == nil {
		err = checkOwned(service, filepath.Join(programDir, programFiles[0]))
		if err == nil {
			err = stopAndDelete(service)
		}
		service.Close()
	}
	if err != nil && !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return err
	}
	if err := errors.Join(removeOwned(dataDir, dataFiles), removeOwned(programDir, programFiles)); err != nil {
		return fmt.Errorf("the service was removed, but some files remain: %w", err)
	}
	fmt.Println("VM Watcher was removed. Remove the VM on the server too, so its token stops working.")
	return nil
}

// checkOwned refuses to touch a service of the same name from other software.
func checkOwned(service *mgr.Service, program string) error {
	config, err := service.Config()
	if err != nil {
		return err
	}
	command, err := windows.DecomposeCommandLine(config.BinaryPathName)
	if err != nil || len(command) == 0 || !strings.EqualFold(command[0], program) {
		return fmt.Errorf("the %s service runs another program: %s. No changes made", serviceName, config.BinaryPathName)
	}
	return nil
}

func stopAndDelete(service *mgr.Service) error {
	state, err := service.Query()
	if err != nil {
		return err
	}
	// A service reports that it stopped shortly before its process ends and
	// closes its files, so wait for the process too.
	var process windows.Handle
	defer func() {
		if process != 0 {
			windows.CloseHandle(process)
		}
	}()
	for deadline := time.Now().Add(time.Minute); state.State != svc.Stopped; {
		if time.Now().After(deadline) {
			return errors.New("the service did not stop within a minute")
		}
		// The process ID can appear only after the service begins to start.
		if process == 0 && state.ProcessId != 0 {
			process, err = windows.OpenProcess(windows.SYNCHRONIZE, false, state.ProcessId)
			// An invalid parameter means that the process has already ended.
			if err != nil && !errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
				return fmt.Errorf("watch the service process: %w", err)
			}
		}
		if state.State != svc.StopPending {
			// It cannot accept this while it is starting, so ask again.
			if _, err := service.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) &&
				!errors.Is(err, windows.ERROR_SERVICE_CANNOT_ACCEPT_CTRL) {
				return err
			}
		}
		time.Sleep(250 * time.Millisecond)
		if state, err = service.Query(); err != nil {
			return err
		}
	}
	if process != 0 {
		if event, err := windows.WaitForSingleObject(process, 30000); err != nil {
			return err
		} else if event != windows.WAIT_OBJECT_0 {
			return errors.New("the service stopped, but its process is still running")
		}
	}
	return service.Delete()
}

// makePrivateDir limits the token and history to administrators, the system and
// the service. New files inherit this. ProgramData is readable by everyone otherwise.
func makePrivateDir(path string) error {
	sid, _, _, err := windows.LookupSID("", serviceAccount)
	if err != nil {
		return err
	}
	const modify = "0x1301bf"
	descriptor, err := windows.SecurityDescriptorFromString(
		"O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;" + modify + ";;;" + sid.String() + ")")
	if err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attributes := windows.SecurityAttributes{SecurityDescriptor: descriptor}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	return windows.CreateDirectory(name, &attributes)
}

func copyFile(source, target string) (err error) {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, output.Close()) }()
	_, err = io.Copy(output, input)
	return err
}

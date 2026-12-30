# VM Watcher

A small, read-only monitoring agent for Linux, Windows and macOS. It measures CPU, memory, swap and storage, and lists processes, services and recent crashes on request.

- One executable with nothing else to install. History is kept in an embedded SQLite file.
- No incoming port. The agent connects out to your server over a secure WebSocket.
- No remote control. A server can only ask for readings.

Use it from the command line on its own, or connect it to a server. **This repository contains only the agent.** To collect readings from many VMs, write a server that follows the [protocol](docs/protocol.md).

## Try it first

Download the archive for your OS and CPU from the [Releases page](https://github.com/Husainshafiu/vm-watcher/releases), or [build it](#build). Extract it into a private directory under your own account and run it there. In PowerShell use `.\vmwatcher.exe`.

The programs are unsigned. macOS blocks one downloaded with a browser until you run `xattr -d com.apple.quarantine vmwatcher`.

```sh
./vmwatcher snapshot
./vmwatcher processes
./vmwatcher services
./vmwatcher host
./vmwatcher events
./vmwatcher run
```

These commands print JSON and exit, except `run`, which records a sample every 15 seconds until Ctrl+C. Inspect unexpired records read-only in ascending sequence order with `./vmwatcher history -after 0 -limit 20`. The next page starts after the last returned sequence. The default location is the user configuration directory under `vmwatcher/samples.db`. Use the same `-dir` with run and history to override it. Run one collector per directory.

- CPU uses consecutive readings. The first stored value is null. The one-shot command takes two readings about a second apart.
- RAM availability and swap usage have separate validity flags. Windows reports file-backed paging and commit counters separately. macOS groups APFS volumes by container. Storage reports up to 32 of the fullest sampled local volumes. Linux includes writable loop-backed filesystems and skips common read-only image formats and single-file mounts such as a container’s `/etc/hosts`. macOS skips non-root read-only mounts. A storage probe that takes more than five seconds raises a warning while CPU and memory sampling continues.
- Processes, services, host facts and events are read on demand, from the CLI or when the server asks. Lists show kernel process names, resident memory where readable and CPU as a share of the whole machine over about a second. Command lines are never read. Unix names can be truncated. Services come from systemd, Windows Service Control Manager or the system launchd domain. At most 8,192 processes are read.
- Events cover seven days of crashes, out-of-memory kills, failed services, disk and hardware errors and unclean shutdowns, plus 24 hours of error-level log entries. Linux reads the systemd journal, Windows the System and Application logs. macOS lists system crash reports only. Messages over 4 KiB in the systemd journal are listed without their text. Recognized passwords and tokens are masked, but review what your applications log. A portable Linux agent needs membership of the `systemd-journal` group.
- SQLite retains up to 24 hours of measurements within a 32 MiB main file. A temporary rollback journal needs additional space. The database contains hostnames, mount paths and readings. Protect the directory with appropriate permissions, including the Windows ACL. A damaged database is renamed to `samples.db.corrupt` and a new one is started. If history cannot be saved while a server is configured, the agent keeps sending live readings with a warning.

## Connect to a server

1. On the VM, run `./vmwatcher keygen agent.token`. It writes the token to that file and prints its digest. Keep the file private. Give every VM its own token, including clones.
2. Register the printed digest on your server. The server never needs the token itself.
3. Start the agent:

```sh
./vmwatcher run -url wss://watcher.example.com/api/vm/v1 -token-file agent.token
```

The server needs a valid certificate. A reverse proxy in front of it must support WebSocket upgrades and forward the Authorization header, and must not show a login page on the agent’s path.

The agent retries with backoff and keeps recording while disconnected. Only the fixed text requests `latest`, `host`, `processes`, `services` and `events` are accepted, without arguments. There is no shell, remote service control or reboot endpoint. To revoke a VM, remove its digest from the server and close its open connection. To rotate, replace both the token and the digest, then restart the agent, which reads the token only when it starts.

## Optional Cloudflare Access

If your server is behind Cloudflare Access, protect the exact agent hostname and path with a **Service Auth** policy and give the agent its [service token](https://developers.cloudflare.com/cloudflare-one/access-controls/service-credentials/service-tokens/).

Create a private file named `cloudflare.token` on the VM. Put the client ID on line one and client secret on line two, without quotes or labels. Use mode 0600 on Unix or an ACL limited to the agent account on Windows. Never commit this file. The agent sends these headers only on the initial handshake and does not follow redirects. The server still checks the separate agent token.

```sh
./vmwatcher run -url wss://watcher.example.com/api/vm/v1 -token-file agent.token -access-file cloudflare.token
```

For a fresh Linux service installation, use a root-owned mode-0600 file and run `sudo ./install-linux.sh watcher.example.com /root/cloudflare.token`. The installer stores a private copy at `/etc/vmwatcher/cloudflare.token`. To rotate, replace the installed copy securely and restart the agent.

## Install on Linux

For a fresh systemd 247+ machine, choose the Linux archive matching `uname -m` (`amd64` for x86_64, `arm64` for aarch64). The packages are unsigned, so check the archive against `SHA256SUMS`. Extract into a private directory and run the installer with your server’s hostname and optional port.

```sh
sha256sum --ignore-missing -c SHA256SUMS
tar -xzf vmwatcher-linux-amd64.tar.gz
sudo ./install-linux.sh watcher.example.com
systemctl status vmwatcher
```

The installer generates the key on the VM and prints the digest to register on your server. If the server created the token, put `--token-stdin` before the hostname and pass the token on standard input instead. It creates a locked `vmwatcher` system account and enables a restricted service that can read the system journal, starts at boot and retries until the server accepts it. It stores the root-only token in `/etc/vmwatcher/agent.token`, the program in `/usr/local/bin/vmwatcher` and data in `/var/lib/vmwatcher`. Inspect service history with `sudo /usr/local/bin/vmwatcher history -dir /var/lib/vmwatcher`. If a fresh install fails, the installer attempts rollback and reports when files must be retained for recovery. Review logs with `sudo journalctl -u vmwatcher`. The installer refuses to overwrite an existing installation. On macOS the agent runs in the foreground.

To update an installed agent, keep its token and history and replace the program. Run this in the directory with the newly extracted archive:

```sh
sudo systemctl stop vmwatcher
sudo install -m 0755 ./vmwatcher /usr/local/bin/vmwatcher.new
sudo mv /usr/local/bin/vmwatcher.new /usr/local/bin/vmwatcher
sudo systemctl start vmwatcher
/usr/local/bin/vmwatcher version
```

To remove the agent with its token and history, run these in order, then remove its digest from the server:

```sh
sudo systemctl disable --now vmwatcher
sudo systemctl clean --what=state,runtime vmwatcher
sudo rm /etc/systemd/system/vmwatcher.service /usr/local/bin/vmwatcher
sudo rm -r /etc/vmwatcher
sudo systemctl daemon-reload
sudo userdel vmwatcher
```

If `getent group vmwatcher` still prints a group, remove it with `sudo groupdel vmwatcher`.

## Install on Windows

Extract the archive and open PowerShell with **Run as administrator** in that folder:

```powershell
.\vmwatcher.exe keygen agent.token
```

This prints the digest to register on your server. If the server created the token, save that token as `agent.token` instead. Then install:

```powershell
Get-Content .\agent.token | .\vmwatcher.exe install watcher.example.com
```

Once it reports that VM Watcher is installed and running, delete your copy with `Remove-Item .\agent.token`. Do not type a token into a command, because PowerShell keeps a history of them.

This installs the `vmwatcher` service. It starts with Windows, restarts after a failure and runs under its own virtual account without administrator rights. The program goes to `C:\Program Files\VM Watcher`. The token, history and `agent.log` go to `C:\ProgramData\vmwatcher`, readable only by administrators, the system and the service. Add `-access-file FILE` before the hostname to store a copy of a Cloudflare credential file. A failed install is rolled back, and an existing one is never overwritten.

Run `.\vmwatcher.exe uninstall` from the extracted folder as administrator to remove the service, its token and its history. It keeps files it does not recognize. The executable is unsigned, so SmartScreen or antivirus software may question it.

To update an installed agent, keep its token and replace the program from the newly extracted folder:

```powershell
Stop-Service vmwatcher
Wait-Process -Name vmwatcher -Timeout 30 -ErrorAction SilentlyContinue
Copy-Item .\vmwatcher.exe "C:\Program Files\VM Watcher\vmwatcher.exe"
Start-Service vmwatcher
& "C:\Program Files\VM Watcher\vmwatcher.exe" version
```

If your server runs behind IIS, enable the **WebSocket Protocol** feature there:

```powershell
Enable-WindowsOptionalFeature -Online -FeatureName IIS-WebSockets -All
```

## Build

Install Go 1.26 or later and put it on `PATH`. Run from the repository root on Linux, macOS or Windows.

```text
go run -mod=readonly ./packaging/release v1.0.0
```

The version is what `vmwatcher version` prints. Without one, the build reports `dev`. On Linux and macOS, `./packaging/build.sh v1.0.0` runs the same command and uses a local SDK at `bin/sdk/go` if Go is absent from `PATH`.

The build runs Go tests and vet with CGO disabled, then cross-compiles Linux x64 and ARM64, Windows x64, and macOS Intel and Apple silicon. It writes `bin/releases`, which contains the five executables, an archive of each with the license files (and the installer for Linux), the license files themselves, and `SHA256SUMS` covering them all. If you share a bare executable, include `LICENSE`, `NOTICE` and `THIRD_PARTY_NOTICES.txt` with it. Update the third-party notices when a dependency changes.

## Release

CI runs on every push to `main` and on every pull request. To publish, push a tag:

```text
git tag v1.0.0
git push origin v1.0.0
```

The release workflow builds with that version, checks the checksums and the `version` output, then creates a GitHub release with every file from `bin/releases` attached. Run it by hand from the Actions tab to rebuild an existing tag.

Verify the full release from the artifact directory with `sha256sum -c SHA256SUMS` on Linux or `shasum -a 256 -c SHA256SUMS` on macOS. On Windows, use `Get-FileHash .\vmwatcher-windows-amd64.zip -Algorithm SHA256` and compare the hash with the matching line in `SHA256SUMS`.

## Security

See [SECURITY.md](SECURITY.md) for what the agent guarantees and how to report a vulnerability.

## License

[Apache License 2.0](LICENSE). The bundled libraries are listed in [THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt).

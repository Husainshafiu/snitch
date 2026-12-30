# Snitch

A small, read-only monitoring agent for Linux, Windows and macOS. It reports CPU, memory, swap, storage, processes, services and recent crashes.

- One executable with nothing else to install.
- No incoming port. It connects out to your server over a secure WebSocket.
- No remote control. A server can only ask for readings.

This repository contains only the agent. Use it on its own from the command line, or write a server that follows the [protocol](docs/protocol.md).

## Try it

Download the archive for your system from the [Releases page](https://github.com/Husainshafiu/snitch/releases), or [build it](#build). Extract it into a private directory and run:

```sh
./snitch snapshot     # CPU, memory, swap and storage
./snitch processes
./snitch services
./snitch host
./snitch events       # recent crashes and errors
./snitch run          # record a sample every 15 seconds until Ctrl+C
./snitch history      # show recorded samples, oldest first
```

In PowerShell, use `.\snitch.exe`. The programs are unsigned, so Windows may warn about them. If macOS blocks yours, run `xattr -d com.apple.quarantine snitch`.

On Linux, add your account to the `systemd-journal` group to see all events.

## Connect to a server

1. Run `./snitch keygen agent.token` on the VM. It saves a token and prints its digest. Keep the file private and give every VM its own token.
2. Register the digest on your server.
3. Start the agent:

```sh
./snitch run -url wss://snitch.example.com/api/vm/v1 -token-file agent.token
```

The server needs a valid certificate. To run the agent as a service on Linux or Windows, install it as shown below. On macOS it runs in the foreground.

## Install on Linux

Requires systemd 247 or later. Use the `amd64` archive for x86_64 or `arm64` for aarch64.

```sh
sha256sum --ignore-missing -c SHA256SUMS
tar -xzf snitch-linux-amd64.tar.gz
sudo ./install-linux.sh snitch.example.com
```

Register the digest it prints on your server. If the server created the token, put `--token-stdin` before the hostname and pass the token on standard input.

| To | Run |
|---|---|
| Check status | `systemctl status snitch` |
| Read logs | `sudo journalctl -u snitch` |
| Show history | `sudo /usr/local/bin/snitch history -dir /var/lib/snitch` |

**Update** from the newly extracted folder:

```sh
sudo systemctl stop snitch
sudo install -m 0755 ./snitch /usr/local/bin/snitch.new
sudo mv /usr/local/bin/snitch.new /usr/local/bin/snitch
sudo systemctl start snitch
```

**Remove** the agent with its token and history, then remove its digest from the server:

```sh
sudo systemctl disable --now snitch
sudo systemctl clean --what=state,runtime snitch
sudo rm /etc/systemd/system/snitch.service /usr/local/bin/snitch
sudo rm -r /etc/snitch
sudo systemctl daemon-reload
sudo userdel snitch
```

## Install on Windows

Extract the archive and open PowerShell as administrator in that folder:

```powershell
.\snitch.exe keygen agent.token
```

Register the digest it prints on your server. If the server created the token, save that as `agent.token` instead. Then install:

```powershell
Get-Content .\agent.token | .\snitch.exe install snitch.example.com
```

Once it reports that Snitch is installed and running, delete your copy with `Remove-Item .\agent.token`.

The token, history and `agent.log` are kept in `C:\ProgramData\snitch`.

**Update** from the newly extracted folder:

```powershell
Stop-Service snitch
Wait-Process -Name snitch -Timeout 30 -ErrorAction SilentlyContinue
Copy-Item .\snitch.exe "C:\Program Files\Snitch\snitch.exe"
Start-Service snitch
```

**Remove** the service with its token and history, then remove its digest from the server:

```powershell
.\snitch.exe uninstall
```

## Cloudflare Access (optional)

Protect the agent's hostname and path with a **Service Auth** policy. Save the [service token](https://developers.cloudflare.com/cloudflare-one/access-controls/service-credentials/service-tokens/) in a private file, with the client ID on line one and the client secret on line two. Then pass that file:

- **Command line:** add `-access-file cloudflare.token` to `snitch run`.
- **Linux:** `sudo ./install-linux.sh snitch.example.com /root/cloudflare.token`. The file must be owned by root with mode 0600.
- **Windows:** add `-access-file cloudflare.token` before the hostname in the install command.

## Good to know

- `snitch history` shows 20 samples by default. Use `-limit` for up to 200, and `-after` with the last `seq` shown for the next page.
- History covers up to 24 hours and is limited to 32 MiB.
- The agent keeps recording while disconnected and reconnects by itself.
- Known passwords and tokens in log messages are masked, but not every secret can be caught. Review what your applications log.
- To replace a token, change it on the VM and its digest on the server, then restart the agent.
- A reverse proxy must support WebSocket upgrades, forward the `Authorization` header and not show a login page on the agent's path.

## Build

With Go 1.26 or later, run this from the repository root:

```sh
go run -mod=readonly ./packaging/release v1.0.0
```

It runs the tests and writes an archive for every platform to `bin/releases`, with their checksums in `SHA256SUMS`.

To publish a release, push a tag such as `v1.0.0`. GitHub Actions builds it and attaches the files.

## Security and license

See [SECURITY.md](SECURITY.md) for the agent's guarantees and how to report a vulnerability. Licensed under the [Apache License 2.0](LICENSE), with bundled libraries listed in [THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt).

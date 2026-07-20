# ewm-one-server

```
ssh retro.example.com -p 6502
```

…and you are at a freshly cold-booted Apple 1, at the Woz Monitor
prompt. Any username, no password. One connection is one machine, and
the machine dies with the connection.

This is the SSH front door for [`ewm`](https://github.com/st3fan/ewm)'s
`ewm one --tty` mode, and the successor to that repo's telnet units:
encrypted, no telnet negotiation hacks needed to stop local echo, and
one long-lived process instead of an inetd-style service per connection.

## How it works

The Apple 1 is a terminal machine — one PIA, bytes in, bytes out — so
`ewm one --tty` needs nothing but a byte stream: keyboard on stdin,
display on stdout, at a wall-clock-true 1.023 MHz. An SSH channel is
exactly that. The server wires one to the other and stays out of the
way.

**No pty is allocated.** The emulator does no terminal control — no
termios, no ioctl, no `isatty` — so the channel talks to plain pipes and
the byte stream passes through untouched in both directions. That
matters: the machine's input includes raw control codes (Ctrl-A…Ctrl-Z
reach the machine, and ESC is the Woz Monitor's cancel-line key), so any
helpful translation in the middle would corrupt a session.

The server does still *acknowledge* the client's `pty-req`, though it
allocates nothing. The OpenSSH client only puts its own terminal into
raw mode when the server acks the pty, and without raw mode the visitor
gets line buffering and local echo, which the monitor cannot work with.

## Build

```sh
make build          # stamps the version from git describe
make check          # vet, gofmt, race tests, govulncheck
```

Dependencies are vendored; `golang.org/x/crypto/ssh` is the only one.

## Configure

Everything is flags:

| Flag | Default | Meaning |
|---|---|---|
| `-port` | `6502` | TCP port to listen on |
| `-addr` | *(all)* | address to bind |
| `-hostkey` | `./ewm-one-server_ed25519` | host key path; generated on first run |
| `-command` | `ewm one --config builtin:apple1 --tty` | the emulator command line, run once per session |
| `-max-sessions` | `32` | concurrent sessions server-wide (0: unlimited) |
| `-max-per-ip` | `4` | concurrent sessions from one address (0: unlimited) |
| `-idle-timeout` | `15m` | hang up after this long with nobody typing |
| `-session-timeout` | `4h` | hard cap on any one session |
| `-v` | | print version and exit |

`-command` is the whole emulator invocation, so serving a different
machine, adding a banner, or pointing at a wrapper script needs no new
flags:

```sh
ewm-one-server -port 6502 \
  -command 'ewm one --config builtin:replica1 --tty --tty-banner /usr/local/share/ewm/banner.txt'
```

It is tokenized once at startup, with quoting handled — a banner path
containing a space survives. Two things are checked before the server
will start:

- **`--tty-telnet` is refused.** It exists to stop *telnet* clients
  echoing locally, and it works by writing `IAC WILL ECHO` (`0xFF`)
  bytes into the stream. Over SSH those land in the display output and
  look like a broken emulator rather than a wrong flag. The systemd
  `ExecStart` in the ewm repo carries this flag, so copy-pasting from
  there is the likely way to meet this error.
- **A missing `--tty` warns** but does not stop the server, since
  `-command` is also how you point at a wrapper script, which has no
  business carrying ewm's flags.

## Deploy

`scripts/systemd/ewm-one-server.service` is a sandboxed unit:

```sh
sudo make install
sudo cp scripts/systemd/ewm-one-server.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now ewm-one-server
systemctl status ewm-one-server
```

The unit runs under `DynamicUser=yes` with a `StateDirectory`, which is
what keeps the host key across restarts — regenerate it and every
returning visitor gets a host-key-changed warning indistinguishable from
an actual attack.

Ports below 1024 additionally need
`AmbientCapabilities=CAP_NET_BIND_SERVICE`.

## Running this in public

Authentication admits everyone by design, and every admitted session is
a process running a 1 MHz emulation loop. Before exposing it:

- **Keep the limits on.** `-max-sessions` and `-max-per-ip` are what
  stand between an open port and an amplifier. Setting either to 0
  disables it, and the server says so in the log at startup.
- **Keep the timeouts on.** Abandoned sessions are the normal case, not
  the exception — people close laptops.
- **Size `MemoryMax` with `-max-sessions`.** Each session is a separate
  emulator process.

The three ways a connection can end are all handled: a clean hangup, an
abrupt drop, and — the one that needs actual machinery — a silent drop,
where the client vanishes without any error ever surfacing. Server-side
keepalives catch that one; without them an abandoned emulator would run
until the server restarted.

## What this server will not do

No port forwarding, no X11, no `exec`, no subsystems, no SFTP or SCP,
and one machine per connection. It runs one program.

## Layout

```
main.go                     flags, wiring, signal handling
internal/emulator/          command tokenizing, launching, process-group lifecycle
internal/sshd/              listener, host key, handshake, channel policy, keepalives
internal/limits/            concurrency and per-address gate
scripts/systemd/            the unit
plans/                      the phased plan this was built from
```

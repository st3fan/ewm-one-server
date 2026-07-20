// Command ewm-one-server serves an emulated Apple 1 over SSH: connect,
// and you are at a freshly cold-booted Woz Monitor. One connection is
// one machine, and the machine dies with the connection.
//
//	ssh retro.example.com -p 6502
//
// Any username, no password. See plans/20260719-01-ssh-server.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/st3fan/ewm-one-server/internal/emulator"
	"github.com/st3fan/ewm-one-server/internal/sshd"
)

// version is stamped at build time:
//
//	go build -ldflags "-X main.version=$(git describe --tags --always)"
var version = "dev"

const defaultCommand = "ewm one --config builtin:apple1 --tty"

// options is the whole configuration surface.
type options struct {
	addr        string
	port        int
	hostKeyPath string
	command     string
	maxSessions int
	maxPerIP    int
	sessionMax  time.Duration
	idleMax     time.Duration
}

func main() {
	var (
		opts        options
		showVersion = flag.Bool("v", false, "print version and exit")
	)
	flag.IntVar(&opts.port, "port", 6502, "TCP port to listen on")
	flag.StringVar(&opts.addr, "addr", "", "address to bind (empty: all interfaces)")
	flag.StringVar(&opts.hostKeyPath, "hostkey", "ewm-one-server_ed25519", "host key path; generated on first run if absent")
	flag.StringVar(&opts.command, "command", defaultCommand, "emulator command line, run once per session")
	flag.IntVar(&opts.maxSessions, "max-sessions", 32, "concurrent sessions server-wide (0: unlimited)")
	flag.IntVar(&opts.maxPerIP, "max-per-ip", 4, "concurrent sessions from one address (0: unlimited)")
	flag.DurationVar(&opts.sessionMax, "session-timeout", 4*time.Hour, "hard cap on one session (0: none)")
	flag.DurationVar(&opts.idleMax, "idle-timeout", 15*time.Minute, "hang up after this long with nobody typing (0: none)")
	flag.Parse()

	if *showVersion {
		fmt.Printf("ewm-one-server %s\n", version)
		return
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	if err := run(log, opts); err != nil {
		log.Error("fatal", "error", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger, opts options) error {
	// Everything that can be wrong with the operator's configuration is
	// established here, before the first visitor arrives.
	args, err := emulator.ParseCommand(opts.command)
	if err != nil {
		return err
	}
	if emulator.LacksTTY(args) {
		log.Warn("command has no --tty flag: the emulator may never read the session's input",
			"command", opts.command)
	}
	if opts.maxSessions <= 0 || opts.maxPerIP <= 0 {
		// Worth saying out loud: authentication admits everyone, and
		// every session is a process running a 1 MHz loop.
		log.Warn("running without a session limit; not advisable on a public instance",
			"max-sessions", opts.maxSessions, "max-per-ip", opts.maxPerIP)
	}

	hostKey, err := sshd.LoadOrGenerateHostKey(opts.hostKeyPath)
	if err != nil {
		return err
	}

	server, err := sshd.New(sshd.Config{
		Addr:           fmt.Sprintf("%s:%d", opts.addr, opts.port),
		HostKey:        hostKey,
		Emulator:       &emulator.Process{Args: args, Log: log},
		Log:            log,
		MaxSessions:    opts.maxSessions,
		MaxPerIP:       opts.maxPerIP,
		SessionTimeout: opts.sessionMax,
		IdleTimeout:    opts.idleMax,
	})
	if err != nil {
		return err
	}
	if err := server.Listen(); err != nil {
		return err
	}

	// SIGINT/SIGTERM cancels the session context, which terminates every
	// running machine, then Shutdown waits for them to actually go.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	served := make(chan error, 1)
	go func() { served <- server.Serve(ctx) }()

	log.Info("serving", "command", opts.command, "hostkey", opts.hostKeyPath, "version", version)

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
		log.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownGrace)
		defer cancel()
		return server.Shutdown(shutdownCtx)
	}
}

// shutdownGrace bounds how long a restart waits for sessions to end.
const shutdownGrace = 10 * time.Second

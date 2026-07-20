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

func main() {
	var (
		port        = flag.Int("port", 6502, "TCP port to listen on")
		addr        = flag.String("addr", "", "address to bind (empty: all interfaces)")
		hostKey     = flag.String("hostkey", "ewm-one-server_ed25519", "host key path; generated on first run if absent")
		command     = flag.String("command", defaultCommand, "emulator command line, run once per session")
		showVersion = flag.Bool("v", false, "print version and exit")
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("ewm-one-server %s\n", version)
		return
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	if err := run(log, *addr, *port, *hostKey, *command); err != nil {
		log.Error("fatal", "error", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger, addr string, port int, hostKeyPath, command string) error {
	// Everything that can be wrong with the operator's configuration is
	// established here, before the first visitor arrives.
	args, err := emulator.ParseCommand(command)
	if err != nil {
		return err
	}
	if emulator.LacksTTY(args) {
		log.Warn("command has no --tty flag: the emulator may never read the session's input",
			"command", command)
	}

	hostKey, err := sshd.LoadOrGenerateHostKey(hostKeyPath)
	if err != nil {
		return err
	}

	server, err := sshd.New(sshd.Config{
		Addr:     fmt.Sprintf("%s:%d", addr, port),
		HostKey:  hostKey,
		Emulator: &emulator.Process{Args: args, Log: log},
		Log:      log,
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

	log.Info("serving", "command", command, "hostkey", hostKeyPath, "version", version)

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

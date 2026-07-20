package sshd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"

	"golang.org/x/crypto/ssh"
)

// serveSession runs one machine on one accepted channel, and does not
// return until that machine is gone.
func (s *Server) serveSession(ctx context.Context, channel ssh.Channel, requests <-chan *ssh.Request, log *slog.Logger) {
	defer channel.Close()

	started := make(chan struct{})
	var startOnce sync.Once

	// gone closes when the client stops sending channel requests, which
	// is how a session that never asks for a shell — an `ssh host id`,
	// or a client that just hangs up — gets released instead of parking
	// a goroutine forever.
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		s.handleRequests(requests, func() { startOnce.Do(func() { close(started) }) }, log)
	}()

	// Nothing runs until the client asks for a shell.
	select {
	case <-started:
	case <-gone:
		return
	case <-ctx.Done():
		return
	}

	// A session may not run forever, however well behaved: an abandoned
	// one that keeps answering keepalives is still an abandoned one.
	if s.cfg.SessionTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.cfg.SessionTimeout)
		defer cancel()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// The emulator reads through a wrapper so the idle watchdog can see
	// whether anyone is still typing.
	input := newActivityReader(channel)

	machine, err := s.cfg.Emulator.Start(ctx, input, channel)
	if err != nil {
		log.Error("starting emulator", "error", err)
		fmt.Fprint(channel.Stderr(), "the machine failed to start\r\n")
		sendExitStatus(channel, 1, log)
		return
	}

	// Atomic: the watchdog goroutine sets it, this one reads it.
	var idle atomic.Bool
	go watchIdle(ctx, input, s.cfg.IdleTimeout, func() {
		idle.Store(true)
		cancel()
	})

	// The machine dies with the connection, whichever ends first.
	exited := make(chan int, 1)
	go func() { exited <- machine.Wait() }()

	select {
	case code := <-exited:
		sendExitStatus(channel, code, log)
	case <-ctx.Done():
		// Say why, when we know: a session that vanishes without
		// explanation looks like a crash.
		switch {
		case idle.Load():
			log.Info("session ended", "reason", "idle", "after", s.cfg.IdleTimeout)
			fmt.Fprintf(channel, "\r\n[disconnected: idle for %s]\r\n", s.cfg.IdleTimeout)
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			log.Info("session ended", "reason", "time limit", "after", s.cfg.SessionTimeout)
			fmt.Fprintf(channel, "\r\n[disconnected: sessions are limited to %s]\r\n", s.cfg.SessionTimeout)
		}
		machine.Terminate()
		<-exited
	}
}

// handleRequests answers the channel requests a session can receive.
// onShell fires when the client asks for its shell.
func (s *Server) handleRequests(requests <-chan *ssh.Request, onShell func(), log *slog.Logger) {
	for req := range requests {
		switch req.Type {
		case "pty-req":
			// We allocate no pty — `ewm one --tty` does no terminal
			// control, so the channel talks to plain pipes. But we must
			// still answer "yes": the OpenSSH client only puts its own
			// terminal into raw mode when the server acks the pty, and
			// without raw mode the user gets line buffering and local
			// echo, which the Woz Monitor cannot work with.
			//
			// So: this reply is deliberately not honest, and changing it
			// to a refusal silently regresses every session to cooked
			// mode. See TestPTYRequestIsAcknowledged.
			reply(req, true, log)
		case "shell":
			reply(req, true, log)
			onShell()
		case "exec", "subsystem":
			// This server runs one program. No arbitrary commands, no
			// SFTP, no scp.
			log.Info("request refused", "type", req.Type)
			reply(req, false, log)
		default:
			// env, window-change, signal, and anything else: the machine
			// has a fixed 40x24 screen and no environment.
			reply(req, false, log)
		}
	}
}

func reply(req *ssh.Request, ok bool, log *slog.Logger) {
	if !req.WantReply {
		return
	}
	if err := req.Reply(ok, nil); err != nil {
		log.Debug("replying to request", "type", req.Type, "error", err)
	}
}

// sendExitStatus tells the client how the machine ended, which is what
// makes `ssh host; echo $?` behave.
func sendExitStatus(channel ssh.Channel, code int, log *slog.Logger) {
	payload := ssh.Marshal(struct{ Status uint32 }{Status: uint32(code)})
	if _, err := channel.SendRequest("exit-status", false, payload); err != nil {
		log.Debug("sending exit-status", "error", err)
	}
}

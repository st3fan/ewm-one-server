package sshd

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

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

	machine, err := s.cfg.Emulator.Start(ctx, channel, channel)
	if err != nil {
		log.Error("starting emulator", "error", err)
		fmt.Fprintf(channel.Stderr(), "the machine failed to start\r\n")
		sendExitStatus(channel, 1, log)
		return
	}

	// The machine dies with the connection, whichever ends first.
	exited := make(chan int, 1)
	go func() { exited <- machine.Wait() }()

	select {
	case code := <-exited:
		sendExitStatus(channel, code, log)
	case <-ctx.Done():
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

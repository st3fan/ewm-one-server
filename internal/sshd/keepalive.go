package sshd

import (
	"context"
	"log/slog"
	"net"
	"time"

	"golang.org/x/crypto/ssh"
)

// Keepalive settings. These exist for one failure mode: the client whose
// laptop lid closed, whose NAT entry expired, whose cable was pulled.
// Nothing about that connection ever returns an error on its own, so
// without an active probe the session's emulator would keep running a
// 1 MHz loop forever with nobody attached.
// Variables rather than constants only so tests can compress them; the
// server never changes them at runtime.
var (
	keepaliveInterval = 30 * time.Second
	keepaliveTimeout  = 15 * time.Second
	keepaliveMisses   = 3
)

// watchConnection cancels the session's context as soon as the client is
// gone, by whichever route notices first:
//
//   - conn.Wait returns on a clean close or a reset (an error we get);
//   - the keepalive probe below notices a silence nobody reports;
//   - TCP keepalive (configured in tuneTCP) eventually errors the socket.
func (s *Server) watchConnection(ctx context.Context, conn *ssh.ServerConn, cancel context.CancelFunc, log *slog.Logger) {
	go func() {
		conn.Wait() // returns when the connection is finished, for any reason
		log.Debug("connection closed")
		cancel()
	}()
	go s.keepalive(ctx, conn, cancel, log)
}

// keepalive probes the client and gives up after keepaliveMisses.
func (s *Server) keepalive(ctx context.Context, conn *ssh.ServerConn, cancel context.CancelFunc, log *slog.Logger) {
	ticker := time.NewTicker(keepaliveInterval)
	defer ticker.Stop()

	misses := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		// SendRequest waits for the reply, and against a silently dead
		// peer that wait never ends — so it gets its own deadline
		// rather than being trusted to return.
		replied := make(chan error, 1)
		go func() {
			_, _, err := conn.SendRequest("keepalive@openssh.com", true, nil)
			replied <- err
		}()

		select {
		case err := <-replied:
			if err != nil {
				log.Debug("keepalive failed", "error", err)
				cancel()
				return
			}
			misses = 0
		case <-time.After(keepaliveTimeout):
			misses++
			log.Debug("keepalive unanswered", "misses", misses)
			if misses >= keepaliveMisses {
				log.Info("client stopped answering, ending session",
					"after", keepaliveInterval*time.Duration(keepaliveMisses))
				cancel()
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

// tuneTCP turns on TCP keepalive as a second line of defence. The OS
// default idle is measured in hours, which is no use to us.
func tuneTCP(conn net.Conn, log *slog.Logger) {
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		return
	}
	err := tcp.SetKeepAliveConfig(net.KeepAliveConfig{
		Enable:   true,
		Idle:     keepaliveInterval,
		Interval: keepaliveTimeout,
		Count:    keepaliveMisses,
	})
	if err != nil {
		log.Debug("configuring TCP keepalive", "error", err)
	}
}

// Package sshd is the SSH front door: it accepts anonymous connections
// and gives each one a freshly booted Apple 1 whose keyboard and display
// are the SSH channel. See plans/20260719-01-ssh-server.md.
package sshd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/st3fan/ewm-one-server/internal/emulator"
	"github.com/st3fan/ewm-one-server/internal/limits"
)

// Config describes one server. The zero value is not useful: HostKey and
// Emulator are required.
type Config struct {
	// Addr is the listen address, e.g. ":6502".
	Addr string
	// HostKey identifies this server to returning clients.
	HostKey ssh.Signer
	// Emulator starts the machine behind each session.
	Emulator emulator.Emulator
	// Log receives one line per session plus diagnostics.
	Log *slog.Logger

	// MaxSessions caps live sessions server-wide; MaxPerIP caps them per
	// source address. Zero means unlimited, which is fine locally and
	// wrong for anything reachable from the internet.
	MaxSessions int
	MaxPerIP    int

	// IdleTimeout ends a session when nobody has typed for this long,
	// SessionTimeout when it has simply gone on long enough. Zero
	// disables either one.
	IdleTimeout    time.Duration
	SessionTimeout time.Duration
}

// Server accepts SSH connections and serves one machine per connection.
type Server struct {
	cfg      Config
	ssh      *ssh.ServerConfig
	log      *slog.Logger
	listener net.Listener
	conns    sync.WaitGroup
	gate     *limits.Gate
}

// New builds a server. The SSH config admits everyone: this is a public
// museum piece, and the "authentication" is that there is nothing behind
// it but an emulated 1976 machine with no filesystem.
func New(cfg Config) (*Server, error) {
	if cfg.HostKey == nil {
		return nil, errors.New("sshd: HostKey is required")
	}
	if cfg.Emulator == nil {
		return nil, errors.New("sshd: Emulator is required")
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}

	sshCfg := &ssh.ServerConfig{
		// Any user, no password, no key — as designed.
		NoClientAuth: true,
		// Clients with PreferredAuthentications=publickey pinned never
		// try "none"; accepting any key keeps them out of an auth loop.
		PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
			return nil, nil
		},
		ServerVersion: "SSH-2.0-ewm_one_server",
	}
	sshCfg.AddHostKey(cfg.HostKey)

	return &Server{
		cfg:  cfg,
		ssh:  sshCfg,
		log:  log,
		gate: limits.New(cfg.MaxSessions, cfg.MaxPerIP),
	}, nil
}

// Listen binds the server's address.
func (s *Server) Listen() error {
	l, err := net.Listen("tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", s.cfg.Addr, err)
	}
	s.listener = l
	return nil
}

// Addr reports the bound address, useful when the port was chosen by the
// kernel (tests bind :0).
func (s *Server) Addr() net.Addr {
	if s.listener == nil {
		return nil
	}
	return s.listener.Addr()
}

// Serve accepts connections until the listener is closed.
func (s *Server) Serve(ctx context.Context) error {
	if s.listener == nil {
		if err := s.Listen(); err != nil {
			return err
		}
	}
	s.log.Info("listening", "addr", s.listener.Addr().String())

	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil // shutting down
			}
			return fmt.Errorf("accepting: %w", err)
		}
		s.conns.Go(func() { s.handle(ctx, conn) })
	}
}

// Close stops accepting new connections.
func (s *Server) Close() error {
	if s.listener == nil {
		return nil
	}
	return s.listener.Close()
}

// Shutdown stops accepting and waits for sessions to end, which they do
// promptly because cancelling the context passed to Serve terminates
// every machine. It gives up waiting when ctx expires — a session must
// never be able to hold the server open.
func (s *Server) Shutdown(ctx context.Context) error {
	err := s.Close()

	drained := make(chan struct{})
	go func() {
		s.conns.Wait()
		close(drained)
	}()

	select {
	case <-drained:
		s.log.Info("all sessions ended")
	case <-ctx.Done():
		s.log.Warn("gave up waiting for sessions to end")
	}
	return err
}

// handshakeTimeout bounds an unauthenticated connection. Without it, a
// client that opens a socket and says nothing holds server resources for
// as long as it likes.
const handshakeTimeout = 15 * time.Second

// handle takes one accepted TCP connection through the SSH handshake and
// into a session.
func (s *Server) handle(ctx context.Context, nconn net.Conn) {
	log := s.log.With("remote", nconn.RemoteAddr().String())
	defer nconn.Close()

	tuneTCP(nconn, log)

	if err := nconn.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		log.Debug("setting handshake deadline", "error", err)
	}
	conn, chans, reqs, err := ssh.NewServerConn(nconn, s.ssh)
	if err != nil {
		log.Info("handshake failed", "error", err)
		return
	}
	defer conn.Close()
	// The deadline was for the handshake only; a session is idle for
	// long stretches by nature (someone is reading BASIC listings).
	if err := nconn.SetDeadline(time.Time{}); err != nil {
		log.Debug("clearing handshake deadline", "error", err)
	}

	log = log.With("user", conn.User(), "client", string(conn.ClientVersion()))
	log.Info("session opened")
	started := time.Now()
	defer func() { log.Info("session closed", "duration", time.Since(started).Round(time.Second)) }()

	// Global requests (keepalives among them) must be serviced or the
	// client stalls waiting for replies.
	go ssh.DiscardRequests(reqs)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// From here on, the death of the connection — by any of its three
	// routes — cancels ctx, and cancelling ctx terminates the machine.
	s.watchConnection(ctx, conn, cancel, log)

	s.serveChannels(ctx, chans, nconn.RemoteAddr(), log)
}

// serveChannels admits one session channel and refuses everything else:
// no port forwarding, no X11, and one machine per connection.
//
// The loop must keep draining after the session starts. A client that
// opens a second channel is entitled to an answer, and if nobody is
// reading `chans` it never gets one — it just hangs, which is a far
// worse failure than a refusal.
func (s *Server) serveChannels(ctx context.Context, chans <-chan ssh.NewChannel, addr net.Addr, log *slog.Logger) {
	var session sync.WaitGroup
	defer session.Wait()

	served := false
	for newChan := range chans {
		if newChan.ChannelType() != "session" {
			log.Info("channel refused", "type", newChan.ChannelType())
			reject(newChan, ssh.UnknownChannelType, "only session channels are supported", log)
			continue
		}
		if served {
			reject(newChan, ssh.ResourceShortage, "one machine per connection", log)
			continue
		}

		// The gate is here, at channel open, rather than at accept: a
		// channel rejection carries a reason string that ssh(1) prints,
		// so a refused visitor is told why instead of watching the
		// connection close for no stated reason.
		release, err := s.gate.Acquire(remoteIP(log, addr))
		if err != nil {
			log.Info("session refused", "reason", err)
			reject(newChan, ssh.ResourceShortage, err.Error(), log)
			continue
		}
		served = true

		channel, requests, err := newChan.Accept()
		if err != nil {
			log.Info("accepting channel", "error", err)
			release()
			continue
		}
		session.Go(func() {
			defer release()
			s.serveSession(ctx, channel, requests, log)
		})
	}
}

// remoteIP is the per-visitor key for rate limiting: the address without
// its port, so a visitor's many connections count together.
func remoteIP(log *slog.Logger, addr net.Addr) string {
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		log.Debug("splitting remote address", "addr", addr.String(), "error", err)
		return addr.String()
	}
	return host
}

func reject(newChan ssh.NewChannel, reason ssh.RejectionReason, msg string, log *slog.Logger) {
	if err := newChan.Reject(reason, msg); err != nil {
		log.Debug("rejecting channel", "error", err)
	}
}

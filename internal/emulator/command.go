// Package emulator launches and supervises one emulator process per SSH
// session. The command line is operator-supplied (the -command flag),
// tokenized and validated once at startup, and reused verbatim for every
// session — see plans/20260719-01-ssh-server.md.
package emulator

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
)

// Tokenize splits a shell-like command string into arguments. It handles
// the quoting a command line actually needs — single quotes (literal),
// double quotes (with backslash escapes), and backslash outside quotes —
// because strings.Fields would silently split a perfectly ordinary
// --tty-banner path that happens to contain a space.
//
// This is deliberately not a shell: no variable expansion, no globbing,
// no operators. The string names a program and its arguments, nothing
// more.
func Tokenize(s string) ([]string, error) {
	var args []string
	var cur strings.Builder
	quoted := false // cur is a real argument, even if it ended up empty

	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			if cur.Len() > 0 || quoted {
				args = append(args, cur.String())
				cur.Reset()
				quoted = false
			}
		case c == '\'':
			end := slices.Index(runes[i+1:], '\'')
			if end < 0 {
				return nil, errors.New("unterminated single quote")
			}
			cur.WriteString(string(runes[i+1 : i+1+end]))
			quoted = true
			i += end + 1
		case c == '"':
			j := i + 1
			for ; j < len(runes) && runes[j] != '"'; j++ {
				// Inside double quotes a backslash escapes the next
				// character, so an embedded quote is reachable.
				if runes[j] == '\\' && j+1 < len(runes) {
					j++
				}
				cur.WriteRune(runes[j])
			}
			if j >= len(runes) {
				return nil, errors.New("unterminated double quote")
			}
			quoted = true
			i = j
		case c == '\\':
			if i+1 >= len(runes) {
				return nil, errors.New("trailing backslash")
			}
			i++
			cur.WriteRune(runes[i])
		default:
			cur.WriteRune(c)
		}
	}
	if cur.Len() > 0 || quoted {
		args = append(args, cur.String())
	}
	return args, nil
}

// ParseCommand tokenizes and validates the -command string, resolving the
// program on PATH. Every failure here is a startup failure by design: a
// typo'd binary must stop the server immediately rather than greet every
// visitor with a black screen.
func ParseCommand(s string) ([]string, error) {
	args, err := Tokenize(s)
	if err != nil {
		return nil, fmt.Errorf("parsing command %q: %w", s, err)
	}
	if len(args) == 0 {
		return nil, errors.New("command is empty")
	}

	// --tty-telnet writes IAC negotiation bytes (0xFF ...) into what is,
	// over SSH, the display stream: the session fills with garbage and
	// it looks like a broken emulator rather than a wrong flag. The
	// systemd ExecStart line in the ewm repo contains this flag, so
	// copy-pasting from there is the obvious way to arrive here.
	if slices.Contains(args, "--tty-telnet") {
		return nil, fmt.Errorf("command %q contains --tty-telnet: telnet negotiation corrupts an SSH session (it is only for the telnet units); use plain --tty", s)
	}

	path, err := exec.LookPath(args[0])
	if err != nil {
		return nil, fmt.Errorf("resolving %q: %w", args[0], err)
	}
	args[0] = path
	return args, nil
}

// LacksTTY reports whether a direct `ewm one` invocation is missing the
// --tty flag that makes it speak stdin/stdout. This is a warning and not
// a startup failure: -command is also how an operator points at a
// wrapper script or a different binary entirely, and such a command has
// no business carrying ewm's flags. Only --tty-telnet is fatal, because
// only it fails silently — it corrupts the stream instead of erroring.
func LacksTTY(args []string) bool {
	if slices.Contains(args, "--tty") {
		return false
	}
	// Heuristic, and only used to phrase a warning: does this look like
	// it drives the emulator directly?
	return strings.Contains(args[0], "ewm") && slices.Contains(args, "one")
}

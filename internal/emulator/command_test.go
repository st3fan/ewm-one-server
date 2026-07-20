package emulator

import (
	"slices"
	"strings"
	"testing"
)

func TestTokenize(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"simple", "ewm one --tty", []string{"ewm", "one", "--tty"}},
		{"extra spaces", "  ewm   one  ", []string{"ewm", "one"}},
		{"tabs and newlines", "ewm\tone\n--tty", []string{"ewm", "one", "--tty"}},
		{"empty", "", nil},
		{
			// The reason this is not strings.Fields: a banner path with
			// a space would otherwise split into two arguments and the
			// emulator would reject the command line.
			"single-quoted path with spaces",
			"ewm one --tty --tty-banner '/srv/my machine/banner.txt'",
			[]string{"ewm", "one", "--tty", "--tty-banner", "/srv/my machine/banner.txt"},
		},
		{
			"double-quoted path with spaces",
			`ewm one --tty --tty-banner "/srv/my machine/banner.txt"`,
			[]string{"ewm", "one", "--tty", "--tty-banner", "/srv/my machine/banner.txt"},
		},
		{"backslash-escaped space", `ewm one --tty-banner /srv/my\ banner.txt`,
			[]string{"ewm", "one", "--tty-banner", "/srv/my banner.txt"}},
		{"escaped quote inside double quotes", `echo "say \"hi\""`, []string{"echo", `say "hi"`}},
		{"single quotes are literal", `echo 'a\b$c'`, []string{"echo", `a\b$c`}},
		{"adjacent quoting concatenates", `echo a"b"c`, []string{"echo", "abc"}},
		{"empty quoted argument survives", `echo ''`, []string{"echo", ""}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Tokenize(tt.in)
			if err != nil {
				t.Fatalf("Tokenize(%q): %v", tt.in, err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("Tokenize(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestTokenizeRejectsUnbalancedQuoting(t *testing.T) {
	for _, in := range []string{`ewm 'one`, `ewm "one`, `ewm one\`} {
		if _, err := Tokenize(in); err == nil {
			t.Errorf("Tokenize(%q) succeeded, want an error", in)
		}
	}
}

func TestParseCommandRejectsTelnetNegotiation(t *testing.T) {
	// The systemd ExecStart line in the ewm repo carries --tty-telnet,
	// so copy-pasting it here is the likely mistake. It must fail at
	// startup: over SSH those IAC bytes land in the display stream and
	// look like a broken emulator rather than a wrong flag.
	_, err := ParseCommand("/bin/echo one --tty-telnet --tty")
	if err == nil {
		t.Fatal("ParseCommand accepted --tty-telnet, want an error")
	}
	if !strings.Contains(err.Error(), "--tty-telnet") {
		t.Errorf("error does not name the flag: %v", err)
	}
}

func TestParseCommandRejectsUnusableCommands(t *testing.T) {
	tests := []struct {
		name string
		in   string
	}{
		{"empty", ""},
		{"whitespace only", "   "},
		{"unterminated quote", `ewm 'one`},
		{"not on PATH", "definitely-not-a-real-binary-9f3a1c one --tty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ParseCommand(tt.in); err == nil {
				t.Errorf("ParseCommand(%q) succeeded, want an error", tt.in)
			}
		})
	}
}

func TestParseCommandResolvesProgramOnPath(t *testing.T) {
	// argv[0] resolves at startup so a typo stops the server rather than
	// greeting every visitor with a black screen.
	args, err := ParseCommand("echo one --tty")
	if err != nil {
		t.Fatalf("ParseCommand: %v", err)
	}
	if !strings.HasPrefix(args[0], "/") {
		t.Errorf("argv[0] = %q, want an absolute resolved path", args[0])
	}
	if !slices.Equal(args[1:], []string{"one", "--tty"}) {
		t.Errorf("args = %q, want the rest untouched", args)
	}
}

func TestLacksTTY(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{"direct invocation with --tty", []string{"/usr/local/bin/ewm", "one", "--tty"}, false},
		{"direct invocation without --tty", []string{"/usr/local/bin/ewm", "one"}, true},
		// A wrapper script has no business carrying ewm's flags, so it
		// must not trip the warning — -command exists precisely so an
		// operator can point at one.
		{"wrapper script", []string{"/usr/local/bin/apple1-wrapper.sh"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := LacksTTY(tt.args); got != tt.want {
				t.Errorf("LacksTTY(%q) = %v, want %v", tt.args, got, tt.want)
			}
		})
	}
}

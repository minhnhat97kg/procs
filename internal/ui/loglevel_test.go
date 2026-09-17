package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// forceColour makes Render actually emit escape sequences: under `go test`
// there is no TTY, so lipgloss's default Ascii profile makes every Render
// the identity and a test that asserts "this is styled" would pass on an
// empty implementation.
func forceColour(t *testing.T) {
	t.Helper()
	old := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.ANSI)
	t.Cleanup(func() { lipgloss.SetColorProfile(old) })
}

// TestLogLevelSeesThroughTheProcessOwnColour: procs gives every process a
// pty, so a framework that colours its own output does — and the level word
// then sits inside escape sequences. Matching the raw line missed every one
// of them, which is why a Spring Boot pane looked entirely unstyled.
func TestLogLevelSeesThroughTheProcessOwnColour(t *testing.T) {
	tests := []struct{ line, want string }{
		{"\x1b[32m2026-09-17 10:00:00.000\x1b[0;39m \x1b[1;31mERROR\x1b[0;39m boom", "ERROR"},
		{"\x1b[2m2026-09-17T10:00:00.000Z\x1b[0;39m \x1b[33m WARN\x1b[0;39m retrying", "WARN"},
		{"\x1b[36m[INFO]\x1b[0m Scanning for projects", "INFO"},
	}
	for _, tc := range tests {
		if got := logLevel(tc.line); got != tc.want {
			t.Errorf("logLevel(%q) = %q, want %q", tc.line, got, tc.want)
		}
	}
}

// TestAlreadyColouredLinesAreLeftAlone: wrapping our style around a line
// that carries its own SGR codes produces a fight over the reset — the
// process's colours win mid-line and ours after it, which reads as
// corruption. The framework also knows more about its own output than a
// regex does, so deferring is the better answer as well as the safe one.
func TestAlreadyColouredLinesAreLeftAlone(t *testing.T) {
	forceColour(t)
	for _, l := range []string{
		"\x1b[1;31mERROR\x1b[0m boom",
		"\x1b[32m2026-09-17 10:00:00.000\x1b[0;39m \x1b[33m WARN\x1b[0;39m retrying",
	} {
		if got := colorLogLine(l); got != l {
			t.Errorf("colorLogLine rewrote an already-coloured line:\n in:  %q\n out: %q", l, got)
		}
	}
}

// TestInfoLineDimsItsPrefixAndMarksItsLevel: INFO is the overwhelming
// majority of these logs, so tinting the whole line says nothing. Dimming
// the identical timestamp column and marking the level word is what makes
// the message the thing you read.
func TestInfoLineDimsItsPrefixAndMarksItsLevel(t *testing.T) {
	forceColour(t)
	const msg = "Started DeviceApiApplication in 8.2s"
	line := "2026-09-17 10:00:00.000  INFO 1 --- [main] c.o.Foo : " + msg
	got := colorLogLine(line)
	if stripANSI(got) != line {
		t.Fatalf("colouring changed the text:\n want %q\n got  %q", line, stripANSI(got))
	}
	if got == line {
		t.Fatal("an INFO line was left entirely unstyled")
	}
	// The message itself must carry no style: it is what the eye should
	// land on, and a styled run here would mean the whole line was tinted.
	if !strings.HasSuffix(got, msg) {
		t.Errorf("the message is styled, want it left plain: %q", got)
	}
}

// TestStackTracesRecede: the frames of an exception are its bulk and carry
// nothing until you have decided to read it; the "Caused by:" line is the
// one you are actually looking for.
func TestStackTracesRecede(t *testing.T) {
	forceColour(t)
	frame := "\tat com.opswat.mem.Foo.bar(Foo.java:42)"
	if got := colorLogLine(frame); got == frame {
		t.Error("a stack frame was left unstyled, want it dimmed")
	}
	cause := "Caused by: java.lang.NullPointerException"
	if got := colorLogLine(cause); got == cause {
		t.Error("a Caused by: line was left unstyled, want it marked")
	}
	if got, want := stripANSI(colorLogLine(frame)), frame; got != want {
		t.Errorf("dimming changed the text: %q", got)
	}
}

// TestLogfmtLevelIsRecognised: bare lowercase "error" is ordinary English in
// these logs and stays unmatched, but `level=error` cannot be prose.
func TestLogfmtLevelIsRecognised(t *testing.T) {
	if got := logLevel(`time=2026-09-17T10:00:00Z level=error msg="boom"`); got != "ERROR" {
		t.Errorf("logfmt level not recognised: got %q", got)
	}
	if got := logLevel("the upstream returned an error page"); got != "" {
		t.Errorf("prose matched as a level: %q", got)
	}
}

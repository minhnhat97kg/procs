package ui

import (
	"regexp"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// logLevelRe finds a level word only where a log line actually puts one: at
// the start, with nothing but timestamp/bracket punctuation in front of it.
// That covers the shapes these processes really emit —
//
//	Spring Boot: "2026-09-16 10:00:00.000  INFO 1 --- [main] c.o.Foo  :"
//	bracketed:   "[ERROR] connection refused"
//	bare:        "WARN: retrying in 2s"
//
// — while a line that merely mentions the word ("the upstream returned an
// ERROR page") keeps the default colour: the leading character class admits
// digits, whitespace and punctuation, plus T and Z for ISO-8601 stamps, but
// no other letters, so a sentence can never lead into the match.
//
// Uppercase only, deliberately. Lowercase "error"/"warning" are ordinary
// English words that turn up mid-prose in these logs constantly; every
// framework in this stack prints its level uppercase. logfmt is the one
// exception, handled below, because `level=error` cannot be prose.
var logLevelRe = regexp.MustCompile(`^[0-9TZ\s\[\]().,:/+|_-]*\b(TRACE|DEBUG|INFO|WARN|WARNING|ERROR|FATAL|SEVERE|CRITICAL)\b`)

// logfmtLevelRe catches `level=error` / `lvl=WARN`, where the key makes the
// value unambiguous whatever its case.
var logfmtLevelRe = regexp.MustCompile(`\b(?:level|lvl|severity)="?([A-Za-z]+)`)

// stackFrameRe matches a Java/JVM stack frame continuation line. These are
// the bulk of an exception and carry no information until you have decided
// to read the exception, so they recede.
var stackFrameRe = regexp.MustCompile(`^\s+(at |\.\.\. \d+ more)`)

// logLevel returns the log level a line announces, or "" when it announces
// none (which is most lines: continuation lines, stack traces, raw output).
// The line is matched with escape sequences removed: a process given a pty
// may well colour its own output, and "\x1b[1;31mERROR\x1b[0m" has to read
// as ERROR, not as an unrecognised line.
func logLevel(line string) string {
	plain := stripANSI(line)
	if m := logLevelRe.FindStringSubmatch(plain); m != nil {
		return m[1]
	}
	if m := logfmtLevelRe.FindStringSubmatch(plain); m != nil {
		return strings.ToUpper(m[1])
	}
	return ""
}

// logLevelStyle maps a level onto a colour, and reports whether it is severe
// enough to tint the whole line. ERROR and WARN are what you scan a log pane
// for, so they take the line; INFO/DEBUG/TRACE are the overwhelming majority
// and only get their level word marked, because colouring every line makes
// the two that matter harder to spot rather than easier.
func logLevelStyle(level string) (lipgloss.Style, bool) {
	switch level {
	case "ERROR", "FATAL", "SEVERE", "CRITICAL":
		return logStyle(colFail), true
	case "WARN", "WARNING":
		return logStyle(colWarn), true
	case "DEBUG", "TRACE":
		return logStyle(colDim), false
	case "INFO":
		return logStyle(colKey), false
	}
	return logStyle(lipgloss.NoColor{}), false
}

// logStyle is the only way this file makes a style: lipgloss expands tabs to
// spaces on Render unless told not to, and a Java stack frame is tab
// indented — colouring it would silently rewrite the text procs captured.
// Every style applied to a log line has to keep the bytes intact.
func logStyle(c lipgloss.TerminalColor) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(c).TabWidth(lipgloss.NoTabConversion)
}

// colorLogLine returns one line coloured, or unchanged when there is nothing
// to say about it.
//
// A line that already carries escape sequences is left exactly as it is: the
// process was given a pty, so it may be colouring itself, and wrapping our
// own style around its codes produces a fight over the reset — its colours
// win in the middle of the line and ours after, which looks like corruption.
// Deferring is also the better outcome: a framework knows more about its own
// output than a regex does.
func colorLogLine(l string) string {
	if ansiSGR.MatchString(l) {
		return l
	}
	switch {
	case strings.HasPrefix(l, "Caused by:"), strings.HasPrefix(l, "\tCaused by:"):
		return logStyle(colFail).Render(l)
	case stackFrameRe.MatchString(l):
		return logStyle(colDim).Render(l)
	}
	loc := logLevelRe.FindStringSubmatchIndex(stripANSI(l))
	level := logLevel(l)
	st, whole := logLevelStyle(level)
	switch {
	case level == "":
		return l
	case whole:
		return st.Render(l)
	case loc == nil:
		// logfmt: the level is somewhere in the middle, so there is no
		// prefix worth dimming — mark nothing rather than guess.
		return l
	default:
		// Dim everything before the level word (the timestamp, the pid, the
		// bracket) so the eye lands on the level and the message, not on the
		// column of identical stamps.
		return logStyle(colDim).Render(l[:loc[2]]) + st.Render(l[loc[2]:loc[3]]) + l[loc[3]:]
	}
}

// colorLogLines colours each line, leaving the caller's slice untouched:
// model.logLines stays plain text, because the search matcher indexes into
// it and must not see escape sequences.
//
// Colour degradation is lipgloss's, not ours: under NO_COLOR or off a TTY
// its renderer drops to the Ascii profile and Render is the identity, so
// this produces exactly the input lines.
func colorLogLines(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = colorLogLine(l)
	}
	return out
}

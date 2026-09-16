package ui

import (
	"regexp"

	"github.com/charmbracelet/lipgloss"
)

// logLevelRe finds a level word only where a log line actually puts one: at
// the start, with nothing but timestamp/bracket punctuation in front of it.
// That covers the three shapes these processes really emit —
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
// framework in this stack prints its level uppercase.
var logLevelRe = regexp.MustCompile(`^[0-9TZ\s\[\]().,:/+|_-]*\b(TRACE|DEBUG|INFO|WARN|WARNING|ERROR|FATAL|SEVERE|CRITICAL)\b`)

// logLevel returns the log level a line announces, or "" when it announces
// none (which is most lines: continuation lines, stack traces, raw output).
func logLevel(line string) string {
	m := logLevelRe.FindStringSubmatch(line)
	if m == nil {
		return ""
	}
	return m[1]
}

// logLevelStyle maps a level onto a colour. INFO/DEBUG/TRACE deliberately
// get no style at all: they are the overwhelming majority of lines, and
// colouring them only makes the two levels that matter harder to spot.
func logLevelStyle(level string) (lipgloss.Style, bool) {
	switch level {
	case "ERROR", "FATAL", "SEVERE", "CRITICAL":
		return lipgloss.NewStyle().Foreground(colFail), true
	case "WARN", "WARNING":
		return lipgloss.NewStyle().Foreground(colWarn), true
	}
	return lipgloss.NewStyle(), false
}

// colorLogLines returns lines coloured by their log level, leaving the
// caller's slice untouched: model.logLines stays plain text, because the
// search matcher indexes into it and must not see escape sequences.
//
// Colour degradation is lipgloss's, not ours: under NO_COLOR or off a TTY
// its renderer drops to the Ascii profile and Render is the identity, so
// this produces exactly the input lines.
func colorLogLines(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		if st, ok := logLevelStyle(logLevel(l)); ok {
			out[i] = st.Render(l)
			continue
		}
		out[i] = l
	}
	return out
}

//go:build linux

package proc

import "testing"

// TestCommIsSplitOnTheLastParen pins the rule parseProcStat depends on:
// comm is attacker-settable via PR_SET_NAME and may contain spaces and
// parentheses, so the closing delimiter is the LAST ')' in the line. Without
// this, switching comm() to the first ')' passes the whole suite.
func TestCommIsSplitOnTheLastParen(t *testing.T) {
	tests := []struct{ line, want string }{
		{"1 (conmon) S 2 3", "conmon"},
		{"1 (a)b(c) S 2 3", "a)b(c"},
		{"1 (my proc) S 2 3", "my proc"},
		{"1 (con) mon) S 2 3", "con) mon"},
		{"no parens here", ""},
	}
	for _, tc := range tests {
		if got := comm(tc.line); got != tc.want {
			t.Errorf("comm(%q) = %q, want %q", tc.line, got, tc.want)
		}
	}
}

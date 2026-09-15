package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/nhathuynh/procs/internal/proc"
)

func snap(name string, deps ...string) proc.Snapshot {
	return proc.Snapshot{Name: name, State: proc.Running, DependsOn: deps}
}

// diamond is the shared fixture: db (no deps); api depends on db; web and
// worker both depend on api; cache (no deps).
func diamond() []proc.Snapshot {
	return []proc.Snapshot{
		snap("db"),
		snap("api", "db"),
		snap("web", "api"),
		snap("worker", "api"),
		snap("cache"),
	}
}

// TestTreeShape flattens the diamond and checks both order and connectors.
func TestTreeShape(t *testing.T) {
	procs := diamond()
	visible, prefixes := buildTree(procs)

	wantOrder := []string{"db", "api", "web", "worker", "cache"}
	if len(visible) != len(wantOrder) {
		t.Fatalf("visible = %v, want %d entries", visible, len(wantOrder))
	}
	for i, want := range wantOrder {
		if got := procs[visible[i]].Name; got != want {
			t.Fatalf("row %d = %q, want %q (order %v)", i, got, want, visible)
		}
	}

	wantPrefix := map[string]string{
		"db":     "",
		"api":    "└─ ",
		"web":    "   ├─ ",
		"worker": "   └─ ",
		"cache":  "",
	}
	for i, idx := range visible {
		name := procs[idx].Name
		if prefixes[i] != wantPrefix[name] {
			t.Errorf("prefix for %q = %q, want %q", name, prefixes[i], wantPrefix[name])
		}
	}
}

// TestTreeMultiDepNestsUnderFirst: depends_on is a DAG, not a tree. A node
// with multiple dependencies nests under its first (primary parent) only.
func TestTreeMultiDepNestsUnderFirst(t *testing.T) {
	procs := []proc.Snapshot{
		snap("api"),
		snap("cache"),
		snap("web", "api", "cache"),
	}
	visible, prefixes := buildTree(procs)

	apiRow, webRow := -1, -1
	for i, idx := range visible {
		switch procs[idx].Name {
		case "api":
			apiRow = i
		case "web":
			webRow = i
		}
	}
	if apiRow == -1 || webRow == -1 {
		t.Fatalf("expected both api and web in %v", visible)
	}
	if webRow != apiRow+1 {
		t.Fatalf("web (row %d) should immediately follow its primary parent api (row %d)", webRow, apiRow)
	}
	if prefixes[webRow] == "" {
		t.Fatalf("web should be nested (non-empty prefix), got %q", prefixes[webRow])
	}

	extra := len(procs[visible[webRow]].DependsOn) - 1
	if extra != 1 {
		t.Fatalf("web should carry 1 extra dependency beyond its primary parent, got %d", extra)
	}
}

// TestTreeCursorWalksVisualOrder: pressing j repeatedly from the top must
// visit processes in exactly the order the rows are drawn, since
// selected()/cursor index into visible directly.
func TestTreeCursorWalksVisualOrder(t *testing.T) {
	m, _ := newModel("db", "api", "web", "worker", "cache")
	m.procs = diamond()
	m.rebuildRows()

	var walked []string
	for i := 0; i < len(m.visible); i++ {
		sel, ok := m.selected()
		if !ok {
			t.Fatalf("no selection at cursor %d", m.cursor)
		}
		walked = append(walked, sel.Name)
		m = press(m, key('j'))
	}
	want := []string{"db", "api", "web", "worker", "cache"}
	if strings.Join(walked, ",") != strings.Join(want, ",") {
		t.Fatalf("walked %v, want %v", walked, want)
	}
}

// TestTreeFilterFallsBackToFlatList: with a filter, the tree is dropped in
// favor of a flat list of just the matches, all with empty prefixes.
func TestTreeFilterFallsBackToFlatList(t *testing.T) {
	m, _ := newModel("db", "api", "web", "worker", "cache")
	m.procs = diamond()
	m.filter.SetValue("w") // matches "web" and "worker", non-adjacent in tree order
	m.rebuildRows()

	if len(m.visible) != 2 {
		t.Fatalf("visible = %v, want 2 matches", m.visible)
	}
	if got := m.procs[m.visible[0]].Name; got != "web" {
		t.Fatalf("visible[0] = %q, want web", got)
	}
	if got := m.procs[m.visible[1]].Name; got != "worker" {
		t.Fatalf("visible[1] = %q, want worker", got)
	}
	for i, p := range m.prefixes {
		if p != "" {
			t.Fatalf("prefix[%d] = %q, want empty during filter", i, p)
		}
	}
}

// TestTreeRowsFitWidth: deep nesting must truncate, never wrap or overflow,
// at a range of pane widths.
func TestTreeRowsFitWidth(t *testing.T) {
	names := []string{"n0", "n1", "n2", "n3", "n4", "n5", "n6", "n7", "n8", "n9"}
	chain := make([]proc.Snapshot, len(names))
	chain[0] = snap(names[0])
	for i := 1; i < len(names); i++ {
		chain[i] = snap(names[i], names[i-1]) // a straight deep chain
	}

	for _, w := range []int{30, 60, 120} {
		m, _ := newModel(names...)
		m.procs = chain
		m.rebuildRows()
		out := m.listPanel(w, 30)
		for i, line := range strings.Split(out, "\n") {
			if lw := lipgloss.Width(line); lw > w {
				t.Fatalf("w=%d line %d is %d cells wide: %q", w, i, lw, line)
			}
		}
	}
}

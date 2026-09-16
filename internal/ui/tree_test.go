package ui

import (
	"reflect"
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

// TestTreeHoistsChildListedBeforeParent: config order lists the child before
// its parent (web depends on api, but web is declared first). The child must
// still flatten immediately after its primary parent, not stay stuck at the
// top — this is the case a naive "single left-to-right scan" implementation
// would get wrong, unlike TestTreeShape's diamond, whose tree order happens
// to already equal config order.
func TestTreeHoistsChildListedBeforeParent(t *testing.T) {
	procs := []proc.Snapshot{
		snap("web", "api"),
		snap("api"),
		snap("cache"),
	}
	visible, prefixes := buildTree(procs)

	var gotOrder, gotPrefixes []string
	for i, idx := range visible {
		gotOrder = append(gotOrder, procs[idx].Name)
		gotPrefixes = append(gotPrefixes, prefixes[i])
	}
	wantOrder := []string{"api", "web", "cache"}
	wantPrefixes := []string{"", "└─ ", ""}
	if strings.Join(gotOrder, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("order = %v, want %v", gotOrder, wantOrder)
	}
	for i := range wantPrefixes {
		if gotPrefixes[i] != wantPrefixes[i] {
			t.Errorf("prefix[%d] (%s) = %q, want %q", i, gotOrder[i], gotPrefixes[i], wantPrefixes[i])
		}
	}
}

// TestTreeCycleRowsAreNotLost: proc.New rejects dependency cycles at load, so
// this can't happen via the normal path, but buildTree itself must not
// silently drop processes if that invariant were ever broken elsewhere. A
// cycle isolated from every root (a depends on b, b depends on a) has no
// entry point for the depth-first walk to reach it from, so without the
// post-walk sweep for unseen indexes, "a" and "b" would vanish from the
// panel entirely.
func TestTreeCycleRowsAreNotLost(t *testing.T) {
	procs := []proc.Snapshot{
		snap("a", "b"),
		snap("b", "a"),
		snap("c"),
	}
	visible, _ := buildTree(procs)

	if len(visible) != len(procs) {
		t.Fatalf("visible = %v (%d rows), want all %d processes present", visible, len(visible), len(procs))
	}
	seen := map[string]bool{}
	for _, idx := range visible {
		seen[procs[idx].Name] = true
	}
	for _, name := range []string{"a", "b", "c"} {
		if !seen[name] {
			t.Errorf("%q missing from visible: %v", name, visible)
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
		// A width assertion alone would also pass for an implementation that
		// rendered every prefix empty (no tree at all) — confirm the tree is
		// actually being drawn, at the width with the most room for it.
		if w == 120 && !strings.Contains(out, "├─") && !strings.Contains(out, "└─") {
			t.Fatalf("w=%d: no connector found, tree does not appear to be rendered:\n%s", w, out)
		}
	}
}

// TestSelectedNestedRowShowsConnector: view.go renders the selected row with
// a separate format string (selStyle) from every other row; the tree prefix
// must appear in both, not just the unselected one.
func TestSelectedNestedRowShowsConnector(t *testing.T) {
	m, _ := newModel("db", "api", "web", "worker", "cache")
	m.procs = diamond()
	m.rebuildRows()

	// Move the cursor onto "web", a nested (non-root) row: db, api, web is
	// rows 0, 1, 2 in tree order (see TestTreeShape).
	m.cursor = 2
	if sel, ok := m.selected(); !ok || sel.Name != "web" {
		t.Fatalf("setup: cursor should select web, got %+v ok=%v", sel, ok)
	}
	out := m.listPanel(60, 20)
	found := false
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "web") {
			found = true
			if !strings.Contains(line, "├─") {
				t.Fatalf("selected row for web is missing its connector: %q", line)
			}
		}
	}
	if !found {
		t.Fatalf("web row not found in rendered panel:\n%s", out)
	}
}

// blockedFixture: web depends on [api, cache] so its static parent is api,
// and cache is a second, later dependency. Only WaitingOn varies.
func blockedFixture(waitingOn string) []proc.Snapshot {
	procs := []proc.Snapshot{
		snap("db"),
		snap("api", "db"),
		snap("cache"),
		snap("web", "api", "cache"),
	}
	if waitingOn != "" {
		procs[3].State, procs[3].WaitingOn = proc.Pending, waitingOn
	}
	return procs
}

// parentOf returns the name of the row above `name` that the tree drew it
// under, i.e. the nearest preceding row with a strictly shallower prefix.
func parentOf(t *testing.T, procs []proc.Snapshot, visible []int, prefixes []string, name string) string {
	t.Helper()
	row := -1
	for i, idx := range visible {
		if procs[idx].Name == name {
			row = i
		}
	}
	if row < 0 {
		t.Fatalf("%q not in the tree", name)
	}
	if prefixes[row] == "" {
		return "" // a root
	}
	for i := row - 1; i >= 0; i-- {
		if lipgloss.Width(prefixes[i]) < lipgloss.Width(prefixes[row]) {
			return procs[visible[i]].Name
		}
	}
	return ""
}

// TestTreeNestsUnderBlockingDependency: a waiting process hangs off whatever
// is actually holding it up right now, not its first static dependency.
func TestTreeNestsUnderBlockingDependency(t *testing.T) {
	procs := blockedFixture("cache")
	visible, prefixes := buildTree(procs)
	if got := parentOf(t, procs, visible, prefixes, "web"); got != "cache" {
		t.Fatalf("web nested under %q, want the blocking dependency %q", got, "cache")
	}
	if len(visible) != len(procs) {
		t.Fatalf("visible has %d rows, want %d (every process must appear once)", len(visible), len(procs))
	}
}

// TestTreeFallsBackToStaticShape: nothing blocking (or a blocker naming a
// process that isn't in the list) keeps the depends_on[0] shape.
func TestTreeFallsBackToStaticShape(t *testing.T) {
	for _, waitingOn := range []string{"", "ghost"} {
		procs := blockedFixture(waitingOn)
		visible, prefixes := buildTree(procs)
		if got := parentOf(t, procs, visible, prefixes, "web"); got != "api" {
			t.Fatalf("waitingOn=%q: web nested under %q, want the static parent %q", waitingOn, got, "api")
		}
	}
}

// TestTreeShapeIsStableAcrossTicks: the same snapshot set must produce the
// identical tree every time — a shape that flickers between ticks is unusable.
func TestTreeShapeIsStableAcrossTicks(t *testing.T) {
	procs := blockedFixture("cache")
	v1, p1 := buildTree(procs)
	for i := 0; i < 5; i++ {
		v2, p2 := buildTree(procs)
		if !reflect.DeepEqual(v1, v2) || !reflect.DeepEqual(p1, p2) {
			t.Fatalf("tick %d differs:\n%v %q\n%v %q", i, v1, p1, v2, p2)
		}
	}
}

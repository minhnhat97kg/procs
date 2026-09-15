package ui

import "github.com/nhathuynh/procs/internal/proc"

// buildTree lays out procs as a depends_on forest, flattened depth-first into
// row order. depends_on is a DAG, not a tree: a node with several
// dependencies nests under its first (primary parent) only — the remaining
// dependencies are not drawn as extra edges here (view.go turns them into a
// "+N deps" suffix on the row instead). Children of a parent, and roots
// themselves, keep procs' own order (config order — see proc.Manager.List).
//
// Returns visible (process indexes into procs, in tree/row order) and
// prefixes (the tree(1)-style connector string for each row, same
// length/index as visible), so the two stay aligned with the existing
// cursor/selected() machinery without any change there.
func buildTree(procs []proc.Snapshot) (visible []int, prefixes []string) {
	idxByName := make(map[string]int, len(procs))
	for i, p := range procs {
		idxByName[p.Name] = i
	}

	children := make(map[int][]int) // parent index -> child indexes, config order
	var roots []int
	for i, p := range procs {
		parent := -1
		if len(p.DependsOn) > 0 {
			if pi, ok := idxByName[p.DependsOn[0]]; ok {
				parent = pi
			}
			// An unresolvable primary dependency can't happen — proc.New
			// validates every depends_on entry at load — but falling back to
			// a root rather than dropping the row is the cheap safe choice.
		}
		if parent == -1 {
			roots = append(roots, i)
		} else {
			children[parent] = append(children[parent], i)
		}
	}

	// seen tracks which indexes the walk below has placed. Every index
	// appears in exactly one of roots/children (built above from a single
	// pass over procs), so the in-loop "if seen[n]" check can never actually
	// fire while walking a real DAG — but seen is still load-bearing after
	// the walk: a dependency cycle isolated from every root (impossible
	// today; proc.New rejects cycles at load, but this is a cheap defensive
	// backstop against that invariant ever breaking) has no root to walk in
	// from, so its members are never visited and would otherwise vanish from
	// the panel silently. The sweep below catches exactly that: anything
	// still unseen once the walk is done is appended flat, in config order,
	// so a broken invariant degrades to "shows up out of place" rather than
	// "disappears".
	seen := make(map[int]bool, len(procs))
	var walk func(nodes []int, ancestorPrefix string, topLevel bool)
	walk = func(nodes []int, ancestorPrefix string, topLevel bool) {
		for i, n := range nodes {
			if seen[n] {
				continue
			}
			seen[n] = true

			prefix := ""
			nextAncestor := ancestorPrefix
			if !topLevel {
				last := i == len(nodes)-1
				if last {
					prefix = ancestorPrefix + "└─ "
					nextAncestor = ancestorPrefix + "   "
				} else {
					prefix = ancestorPrefix + "├─ "
					nextAncestor = ancestorPrefix + "│  "
				}
			}
			visible = append(visible, n)
			prefixes = append(prefixes, prefix)
			walk(children[n], nextAncestor, false)
		}
	}
	walk(roots, "", true)
	for i := range procs {
		if !seen[i] {
			visible = append(visible, i)
			prefixes = append(prefixes, "")
		}
	}
	return visible, prefixes
}

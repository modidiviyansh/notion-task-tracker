package docs

import (
	"cmp"
	"context"
	"slices"
	"strings"
)

// node is a page as the tree sees it: no body.
type node struct {
	ID, Parent int64
	Title      string
	Archived   bool
	UpdatedAt  string
	Depth      int // filled by tree
}

// Level is how far a tree row is indented; the stylesheet sets the step.
func (n node) Level() int { return min(n.Depth, 8) }

type index map[int64]node

func (d *docs) index(ctx context.Context) (index, error) {
	rows, err := d.app.RDB.QueryContext(ctx, `SELECT id, IFNULL(parent_id,0), title, archived, updated_at
		FROM docs LIMIT 10000`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := index{}
	for rows.Next() {
		var n node
		if err := rows.Scan(&n.ID, &n.Parent, &n.Title, &n.Archived, &n.UpdatedAt); err != nil {
			return nil, err
		}
		out[n.ID] = n
	}
	return out, rows.Err()
}

// ancestors are the pages above id, outermost first.
func (ix index) ancestors(id int64) []node {
	var out []node
	seen := map[int64]bool{id: true}
	for p := ix[id].Parent; p != 0 && !seen[p]; p = ix[p].Parent {
		n, ok := ix[p]
		if !ok {
			break
		}
		seen[p] = true
		out = append(out, n)
	}
	slices.Reverse(out)
	return out
}

// shownUnder is the nearest page above n that is not archived, or 0.
func (ix index) shownUnder(n node) int64 {
	above := ix.ancestors(n.ID)
	for i := len(above) - 1; i >= 0; i-- {
		if !above[i].Archived {
			return above[i].ID
		}
	}
	return 0
}

func byTitle(a, b node) int {
	return cmp.Or(strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)), cmp.Compare(a.ID, b.ID))
}

// tree lists the live pages depth first, sub-pages after their parent. A page
// under an archived one shows under the next live page up.
func (ix index) tree() []node {
	kids := map[int64][]node{}
	for _, n := range ix {
		if !n.Archived {
			p := ix.shownUnder(n)
			kids[p] = append(kids[p], n)
		}
	}
	for _, list := range kids {
		slices.SortFunc(list, byTitle)
	}
	var out []node
	seen := map[int64]bool{}
	var walk func(parent int64, depth int)
	walk = func(parent int64, depth int) {
		for _, n := range kids[parent] {
			if seen[n.ID] {
				continue
			}
			seen[n.ID] = true
			n.Depth = depth
			out = append(out, n)
			walk(n.ID, depth+1)
		}
	}
	walk(0, 0)
	return out
}

// children are the pages shown directly under id.
func (ix index) children(id int64) []node {
	var out []node
	for _, n := range ix {
		if !n.Archived && ix.shownUnder(n) == id {
			out = append(out, n)
		}
	}
	slices.SortFunc(out, byTitle)
	return out
}

type option struct {
	ID       int64
	Label    string
	Selected bool
}

// parents are the choices of parent for page self (0 for a new page): every
// live page outside its own subtree, plus the ones the form already names, so
// that saving never moves a page by accident.
func (ix index) parents(self, selected int64, keep ...int64) []option {
	inside := func(id int64) bool {
		if self == 0 {
			return false
		}
		if id == self {
			return true
		}
		return slices.ContainsFunc(ix.ancestors(id), func(a node) bool { return a.ID == self })
	}
	var out []option
	listed := map[int64]bool{}
	for _, n := range ix.tree() {
		if inside(n.ID) {
			continue
		}
		listed[n.ID] = true
		out = append(out, option{ID: n.ID, Label: strings.Repeat("– ", min(n.Depth, 8)) + n.Title, Selected: n.ID == selected})
	}
	for _, id := range append(keep, selected) {
		n, ok := ix[id]
		if !ok || listed[id] {
			continue
		}
		listed[id] = true
		label := n.Title
		if n.Archived {
			label += " (archived)"
		}
		out = append(out, option{ID: id, Label: label, Selected: id == selected})
	}
	return out
}

func sortByTitle(list []node) { slices.SortFunc(list, byTitle) }

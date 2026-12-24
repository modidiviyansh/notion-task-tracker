package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"updesk/internal/core"
)

// Branch is a main task with those of its subtasks that belong to the same
// group of a list.
type Branch struct {
	Group    int64 // the project or first owner it is listed under, else 0
	Task     Task
	Context  bool // Task is only here to hold its subtasks: it did not match
	Subtasks []Task
}

// treeRows bounds the matching rows one list reads. Only their ids are read.
const treeRows = 20000

// ListTree is List grouped into families: one page counts main tasks, and each
// comes with its matching subtasks, so a family is never split. groupBy is
// "project", "person", "due" or "" and decides the order; subtasks follow the
// order they were written in.
func (s *Store) ListTree(ctx context.Context, u *core.User, f Filter, groupBy string) ([]Branch, bool, error) {
	if !signedIn(u) {
		return nil, false, nil
	}
	where, args, err := conditions(u, f)
	if err != nil {
		return nil, false, err
	}
	where, args, order, err := tabConditions(s, u, f, where, args)
	if err != nil {
		return nil, false, err
	}

	// Inside a group, finished work goes last, or newest first on Completed.
	within := focusOrder
	switch f.Tab {
	case TabShipped:
		within = doneOrder
	case TabAll:
		within = `t.status IN ('done','archived'), ` + focusOrder
	}

	join, group := "", "0"
	switch groupBy {
	case "project":
		group = `COALESCE(t.project_id,0)`
		join = `LEFT JOIN projects pr ON pr.id = t.project_id`
		order = `(t.project_id IS NULL), pr.name COLLATE NOCASE, t.project_id, ` + within
	case "due":
		order = `(t.due_date IS NULL), t.due_date, t.priority = 0, t.priority, t.id`
	case "person":
		group = `COALESCE(fo.id,0)`
		join = `LEFT JOIN users fo ON fo.id = ` + firstOwner
		order = `(fo.id IS NULL), fo.name COLLATE NOCASE, fo.id, ` + within
	}

	// A parent the viewer cannot see does not gather its subtasks.
	parentVis, parentArgs := Visible(u, "p")

	type key struct{ group, root int64 }
	type family struct {
		key
		matched bool
		subs    []int64
	}
	var families []*family
	seen := map[key]*family{}
	_, err = collect(ctx, s.app.RDB, func(r *sql.Rows, id *int64) error {
		var parent, g int64
		if err := r.Scan(id, &parent, &g); err != nil {
			return err
		}
		k := key{g, *id}
		if parent != 0 {
			k.root = parent
		}
		fam := seen[k]
		if fam == nil {
			fam = &family{key: k}
			seen[k], families = fam, append(families, fam)
		}
		if parent == 0 {
			fam.matched = true
		} else {
			fam.subs = append(fam.subs, *id)
		}
		return nil
	}, `SELECT t.id, COALESCE(p.id,0), `+group+` FROM tasks t `+join+`
		LEFT JOIN tasks p ON p.id = t.parent_id AND `+parentVis+`
		WHERE `+strings.Join(where, " AND ")+` ORDER BY `+order+` LIMIT ?`,
		append(append(parentArgs, args...), treeRows)...)
	if err != nil {
		return nil, false, err
	}

	size := perPage(f.PerPage)
	start := (min(max(f.Page, 1), 100000) - 1) * size
	more := len(families) > start+size
	families = families[min(start, len(families)):min(start+size, len(families))]

	var ids []int64
	for _, fam := range families {
		slices.Sort(fam.subs)
		ids = append(append(ids, fam.root), fam.subs...)
	}
	slices.Sort(ids)
	ids = slices.Compact(ids) // a parent may head families in two groups
	if len(ids) == 0 {
		return nil, more, nil
	}
	tasks, err := s.load(ctx, u, ids, f.WithBody)
	if err != nil {
		return nil, false, err
	}
	byID := make(map[int64]Task, len(tasks))
	for _, t := range tasks {
		byID[t.ID] = t
	}

	var out []Branch
	for _, fam := range families {
		root, ok := byID[fam.root]
		if !ok {
			continue // gone since the first read
		}
		b := Branch{Group: fam.group, Task: root, Context: !fam.matched}
		for _, id := range fam.subs {
			if t, ok := byID[id]; ok {
				b.Subtasks = append(b.Subtasks, t)
			}
		}
		out = append(out, b)
	}
	return out, more, nil
}

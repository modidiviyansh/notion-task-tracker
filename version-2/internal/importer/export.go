package importer

import (
	"encoding/csv"
	"io"
	"net/http"
	"strings"

	"updesk/internal/core"
	"updesk/internal/store"
)

// The columns the import reads keep their names, so the file reads back.
var exportHeader = []string{"Task Name", "Status", "Priority", "Assignee", "Due Date", "Completed At",
	"Parent Task", "Task Details", "Project", "Key", "Source", "Created At", "Created By", "Notion ID"}

var priorityNames = [5]string{"", "P1 - Urgent", "P2 - High", "P3 - Medium", "P4 - Low"}

// What a spreadsheet may read as the start of a formula.
const formulaStart = "=+-@\t\r\n"

// neutral stops a spreadsheet from running a cell as a formula.
func neutral(s string) string {
	if s != "" && strings.ContainsRune(formulaStart, rune(s[0])) {
		return "'" + s
	}
	return s
}

// plain undoes neutral, so that an export reads back as it was.
func plain(s string) string {
	if len(s) > 1 && s[0] == '\'' && strings.ContainsRune(formulaStart, rune(s[1])) {
		return s[1:]
	}
	return s
}

func row(t store.Task) []string {
	var who []string
	for _, p := range t.Assignees {
		who = append(who, p.Name)
	}
	out := []string{t.Title, core.StatusLabel(t.Status), priorityNames[t.Priority], strings.Join(who, ", "),
		t.DueDate, t.CompletedAt, t.ParentTitle, t.Body, t.ProjectName, t.Key(), t.Source, t.CreatedAt,
		t.CreatorName, t.ExternalID}
	for i := range out {
		out[i] = neutral(out[i])
	}
	return out
}

// export writes every task, a page at a time so memory stays small.
func (im *importer) export(w http.ResponseWriter, r *http.Request, u *core.User) {
	page := func(n int) ([]store.Task, bool, error) {
		return im.store.List(r.Context(), u, store.Filter{Tab: store.TabAll, Page: n, PerPage: 500, WithBody: true})
	}
	tasks, more, err := page(1)
	if err != nil {
		im.app.ServerError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="updesk-tasks-`+im.app.Today()+`.csv"`)
	io.WriteString(w, "\ufeff") // so spreadsheets read it as UTF-8
	out := csv.NewWriter(w)
	out.Write(exportHeader)
	for n := 2; ; n++ {
		for _, t := range tasks {
			out.Write(row(t))
		}
		out.Flush()
		if err := out.Error(); err != nil {
			return // the reader went away
		}
		if !more {
			return
		}
		if tasks, more, err = page(n); err != nil {
			// Cut the connection: a short file must not look like a whole one.
			im.app.Log.Error("export", "error", err)
			panic(http.ErrAbortHandler)
		}
	}
}

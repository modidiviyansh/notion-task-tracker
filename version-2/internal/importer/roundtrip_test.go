package importer

import (
	"net/http"
	"strings"
	"testing"
)

// UpDesk's own export, uploaded again, must change nothing.
func TestExportReadsBack(t *testing.T) {
	env, im := setup(t)
	data := sheet(
		cells{"Task Name": "-5% discount rollout", "Notion ID": "a", "Status": "To Do", "Task Details": "- first step\n- second step"},
		cells{"Task Name": "+91 helpline", "Notion ID": "b", "Status": "Done", "Completed At": "2026-01-09T06:30:00Z", "Due Date": "2026-01-10"},
		cells{"Task Name": "Cancelled stall", "Notion ID": "c", "Status": "Cancelled", "End Date": "2026-01-05"},
		cells{"Task Name": "'quoted' name", "Notion ID": "d"},
	)
	apply := func(data string) {
		t.Helper()
		p := readPlan(t, im, data)
		if _, err := im.store.Import(t.Context(), env.Admin, p.rows, true); err != nil {
			t.Fatal(err)
		}
	}
	apply(data)
	if _, err := env.DB.Exec(`UPDATE tasks SET status = 'archived' WHERE external_id = 'b'`); err != nil {
		t.Fatal(err)
	}
	all := func() string {
		t.Helper()
		var out string
		if err := env.RDB.QueryRow(`SELECT group_concat(title || '|' || body || '|' || status || '|' || COALESCE(completed_at,'-'), '#')
			FROM (SELECT * FROM tasks ORDER BY external_id)`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := all()
	res := env.Get(env.Admin, "/team/export")
	if res.Code != http.StatusOK {
		t.Fatal(res.Code)
	}
	apply(res.Body.String())
	if after := all(); after != before {
		t.Errorf("re-import changed the tasks:\n%q\n%q", before, after)
	}
	// An End Date alone does not make a cancelled task shipped.
	if !strings.Contains(before, "Cancelled stall||archived|-") || !strings.Contains(before, "archived|2026-01-09T06:30:00Z") {
		t.Errorf("tasks: %q", before)
	}
}

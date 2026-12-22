package docs

import (
	"net/http"
	"strings"
	"testing"
)

// The indent is set by the stylesheet, so that a narrow screen can shrink it,
// and a search match is ink on gold in both themes.
func TestStyles(t *testing.T) {
	env := setup(t)
	id := int64(0)
	for range 11 {
		id = create(t, env, env.Member, "Level", "", id)
	}
	list := want(t, env.Get(env.Member, "/docs"), http.StatusOK)
	if strings.Contains(list, "padding-left") || !strings.Contains(list, `style="--depth: 1"`) ||
		!strings.Contains(list, `style="--depth: 8"`) || strings.Contains(list, `style="--depth: 9"`) {
		t.Error("rows do not carry their depth")
	}
	css := want(t, env.Get(nil, "/static/docs/docs.css"), http.StatusOK)
	for _, rule := range []string{
		".doc-hit mark { background: var(--gold); color: var(--ink);",
		".list-row.doc-row { padding-left: calc(var(--depth) * 20px); }",
		"@media (max-width: 600px) { .list-row.doc-row { padding-left: calc(var(--depth) * 8px); } }",
	} {
		if !strings.Contains(css, rule) {
			t.Errorf("docs.css lacks %q", rule)
		}
	}
}

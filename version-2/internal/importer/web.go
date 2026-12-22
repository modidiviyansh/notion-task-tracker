package importer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"updesk/internal/core"
	"updesk/internal/store"
)

const maxFile = 5 << 20

type pageData struct {
	Preview          *plan
	Created, Updated int
	Token            string // names the exact file that was previewed
}

func (im *importer) show(w http.ResponseWriter, r *http.Request, u *core.User, d pageData) {
	im.views.Render(w, r, u, "import.html", core.Page{Title: "Import CSV", Nav: "team", Data: d})
}

func (im *importer) form(w http.ResponseWriter, r *http.Request, u *core.User) {
	im.show(w, r, u, pageData{})
}

// The previewed file waits in the data directory, one per admin, until it is
// applied, replaced or the server restarts.
func (im *importer) pending(u *core.User) string {
	return filepath.Join(im.app.Config.DataDir, fmt.Sprintf("import-pending-%d.csv", u.ID))
}

func (im *importer) forgetPending() {
	old, _ := filepath.Glob(filepath.Join(im.app.Config.DataDir, "import-pending-*.csv"))
	for _, f := range old {
		if err := os.Remove(f); err != nil {
			im.app.Log.Warn("old import file not removed", "error", err)
		}
	}
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// upload is both steps of POST /team/import: a file gives a preview; "apply"
// imports the previewed file.
func (im *importer) upload(w http.ResponseWriter, r *http.Request, u *core.User) {
	if token := r.PostFormValue("apply"); token != "" {
		im.apply(w, r, u, token)
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		im.app.BadRequest(w, r, u, "Choose a CSV file to upload.")
		return
	}
	defer file.Close()
	if header.Size > maxFile {
		im.app.Fail(w, r, u, http.StatusRequestEntityTooLarge, "The file is larger than 5 MB.")
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, maxFile))
	if err != nil {
		im.app.ServerError(w, r, err)
		return
	}
	p, err := im.plan(r.Context(), bytes.NewReader(data))
	if err != nil {
		im.refuse(w, r, u, err)
		return
	}
	res, err := im.store.Import(r.Context(), u, p.rows, false)
	if err != nil {
		im.refuse(w, r, u, err)
		return
	}
	p.unlinked(res.Unlinked)
	if err := os.WriteFile(im.pending(u), data, 0o600); err != nil {
		im.app.ServerError(w, r, err)
		return
	}
	im.show(w, r, u, pageData{Preview: p, Created: res.Created, Updated: res.Updated, Token: digest(data)})
}

func (im *importer) apply(w http.ResponseWriter, r *http.Request, u *core.User, token string) {
	data, err := os.ReadFile(im.pending(u))
	if errors.Is(err, fs.ErrNotExist) || err == nil && digest(data) != token {
		im.app.Flash(w, "error", "That preview has expired. Upload the file again.")
		http.Redirect(w, r, "/team/import", http.StatusSeeOther)
		return
	}
	if err != nil {
		im.app.ServerError(w, r, err)
		return
	}
	p, err := im.plan(r.Context(), bytes.NewReader(data))
	if err != nil {
		im.refuse(w, r, u, err)
		return
	}
	res, err := im.store.Import(r.Context(), u, p.rows, true)
	if err != nil {
		im.refuse(w, r, u, err)
		return
	}
	if err := os.Remove(im.pending(u)); err != nil {
		im.app.Log.Warn("import file not removed", "error", err)
	}
	message := fmt.Sprintf("Imported: %d new, %d updated.", res.Created, res.Updated)
	if n := len(p.Unmatched); n > 0 {
		message += fmt.Sprintf(" %d names matched nobody, so those tasks have no such assignee.", n)
	}
	im.app.Flash(w, "ok", message)
	http.Redirect(w, r, "/team/import", http.StatusSeeOther)
}

// refuse explains a bad file; anything else is our fault.
func (im *importer) refuse(w http.ResponseWriter, r *http.Request, u *core.User, err error) {
	var file badFile
	var input store.InputError
	if errors.As(err, &file) || errors.As(err, &input) {
		im.app.BadRequest(w, r, u, err.Error())
		return
	}
	im.app.ServerError(w, r, err)
}

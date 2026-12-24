package connect

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"updesk/internal/core"
	"updesk/internal/dates"
	"updesk/internal/store"
)

const (
	maxName        = 100
	maxQueryText   = 200
	maxDescription = 20_000
	maxPeople      = 20
	sameTitle      = time.Minute // a repeat within this is a retry, not a new task
)

var errSorry = errors.New("Something went wrong on our side. Try again.")

// explain keeps internal errors inside.
func (s *service) explain(tool string, err error) error {
	var input store.InputError
	switch {
	case errors.As(err, &input):
		return input
	case errors.Is(err, store.ErrNotFound):
		return errors.New("Not found, or not yours to see.")
	case errors.Is(err, store.ErrForbidden):
		return store.ErrForbidden
	}
	s.app.Log.Error("tool failed", "tool", tool, "error", err)
	return errSorry
}

type none struct{}

type findInput struct {
	Query   string `json:"query,omitempty" jsonschema:"words to look for, or a key such as UP-12"`
	Project string `json:"project,omitempty" jsonschema:"only this project: a name from list_projects"`
	Page    int    `json:"page,omitempty" jsonschema:"page number, from 1"`
}

type taskInput struct {
	Title       string   `json:"title" jsonschema:"what needs doing, in one line"`
	Project     string   `json:"project,omitempty" jsonschema:"a name from list_projects"`
	Description string   `json:"description,omitempty" jsonschema:"details in Markdown"`
	DueDate     string   `json:"due_date,omitempty" jsonschema:"YYYY-MM-DD; only if the person gave a date"`
	Priority    *int     `json:"priority,omitempty" jsonschema:"1 (urgent) to 4 (low); only if the person gave one"`
	Assignees   []string `json:"assignees,omitempty" jsonschema:"names from list_people; leave out to assign it to the person you act for"`
	Expected    *float64 `json:"expected_hours,omitempty" jsonschema:"hours it should take, such as 2.5; only if the person gave them"`
}

type subtaskInput struct {
	Parent    string   `json:"parent" jsonschema:"key of the parent task, such as UP-12"`
	Title     string   `json:"title" jsonschema:"what needs doing, in one line"`
	DueDate   string   `json:"due_date,omitempty" jsonschema:"YYYY-MM-DD; only if the person gave a date"`
	Priority  *int     `json:"priority,omitempty" jsonschema:"1 (urgent) to 4 (low); only if the person gave one"`
	Assignees []string `json:"assignees,omitempty" jsonschema:"names from list_people; leave out to assign it to the person you act for"`
	Expected  *float64 `json:"expected_hours,omitempty" jsonschema:"hours it should take, such as 2.5; only if the person gave them"`
}

type taskRef struct {
	Key     string `json:"key"`
	Title   string `json:"title"`
	Project string `json:"project,omitempty"`
	Status  string `json:"status"`
}

// made is what an add reports back. No description is ever sent out.
type made struct {
	taskRef
	Parent    string   `json:"parent,omitempty"`
	DueDate   string   `json:"due_date,omitempty"`
	Priority  int      `json:"priority,omitempty"`
	Assignees []string `json:"assignees"`
	URL       string   `json:"url"`
	// Set when nothing was made: the task above is the one already there.
	AlreadyExisted bool   `json:"already_existed,omitempty"`
	Note           string `json:"note,omitempty"`
}

func (s *service) addTools(server *mcp.Server) {
	reads := func(title string) *mcp.ToolAnnotations {
		return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true, DestructiveHint: new(false), OpenWorldHint: new(false)}
	}
	adds := func(title string) *mcp.ToolAnnotations {
		return &mcp.ToolAnnotations{Title: title, DestructiveHint: new(false), OpenWorldHint: new(false)}
	}
	tool := func(name, title, description string, hints func(string) *mcp.ToolAnnotations) *mcp.Tool {
		return &mcp.Tool{Name: name, Title: title, Description: description, Annotations: hints(title)}
	}
	addTool(s, server, tool("whoami", "Who am I",
		"Who you are acting for, and today's date in India.", reads), s.whoami)
	addTool(s, server, tool("list_projects", "List projects",
		"The projects a task can go in.", reads), s.listProjects)
	addTool(s, server, tool("list_people", "List people",
		"Names of the people a task can be assigned to.", reads), s.listPeople)
	addTool(s, server, tool("find_tasks", "Find tasks",
		"Open tasks this person can see, most urgent first, 50 a page.", reads), s.findTasks)
	addTool(s, server, tool("add_task", "Add a task",
		"Create a task. Never invent a due date or priority. It cannot be edited or deleted from here.", adds), s.addTask)
	addTool(s, server, tool("add_subtask", "Add a subtask",
		"Create a subtask under an existing task. Never invent a due date or priority.", adds), s.addSubtask)
}

func (s *service) whoami(_ context.Context, u *core.User, _ none) (any, error) {
	now := s.app.Now().In(s.app.IST)
	return map[string]string{
		"name":     u.Name,
		"today":    s.app.Today(),
		"weekday":  now.Weekday().String(),
		"timezone": "Asia/Kolkata",
	}, nil
}

func (s *service) listProjects(ctx context.Context, _ *core.User, _ none) (any, error) {
	projects, err := s.store.Projects(ctx, false)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(projects))
	for _, p := range projects {
		names = append(names, p.Name)
	}
	return map[string]any{"projects": names}, nil
}

func (s *service) listPeople(ctx context.Context, _ *core.User, _ none) (any, error) {
	users, err := s.store.ActiveUsers(ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(users))
	for _, p := range users {
		names = append(names, p.Name)
	}
	return map[string]any{"people": names}, nil
}

// project resolves a typed name; "" is no project.
func (s *service) project(ctx context.Context, name string) (int64, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return 0, nil
	}
	if utf8.RuneCountInString(name) > maxName {
		return 0, store.InputError("That project name is too long.")
	}
	p, err := s.store.ProjectBySlug(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return 0, store.InputError(fmt.Sprintf("There is no project called %q. Use list_projects.", name))
	}
	return p.ID, err
}

// people resolves typed names. None given is nil, which the store reads as
// "the person who is asking". A name that matches nobody stops everything.
// Only a full or first name counts: nothing added here can be taken back, so the
// start of a name is not enough.
func (s *service) people(ctx context.Context, u *core.User, names []string) ([]int64, error) {
	if len(names) == 0 {
		return nil, nil
	}
	if len(names) > maxPeople {
		return nil, store.InputError("That is too many people for one task.")
	}
	ids := make([]int64, 0, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		switch {
		case name == "" || utf8.RuneCountInString(name) > maxName:
			return nil, store.InputError("Give each assignee by name, as list_people shows it.")
		case strings.EqualFold(name, "me") || strings.EqualFold(name, "myself"):
			ids = append(ids, u.ID)
			continue
		}
		p, err := s.store.UserByName(ctx, name)
		if err == nil && !strings.EqualFold(p.Name, name) && !strings.EqualFold(strings.Fields(p.Name)[0], name) {
			err = store.ErrNotFound
		}
		if errors.Is(err, store.ErrNotFound) {
			return nil, store.InputError(fmt.Sprintf("Nobody on the team is called %q. Use list_people.", name))
		}
		if err != nil {
			return nil, err
		}
		ids = append(ids, p.ID)
	}
	return ids, nil
}

func (s *service) findTasks(ctx context.Context, u *core.User, in findInput) (any, error) {
	if utf8.RuneCountInString(in.Query) > maxQueryText {
		return nil, store.InputError("Search for something shorter.")
	}
	project, err := s.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	page := min(max(in.Page, 1), 100000)
	tasks, more, err := s.store.List(ctx, u, store.Filter{Tab: store.TabFocus, Search: in.Query, ProjectID: project, Page: page})
	if err != nil {
		return nil, err
	}
	out := make([]taskRef, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, ref(t))
	}
	return map[string]any{"tasks": out, "page": page, "more": more}, nil
}

func ref(t store.Task) taskRef {
	return taskRef{Key: t.Key(), Title: t.Title, Project: t.ProjectName, Status: core.StatusLabel(t.Status)}
}

func priority(p *int) (int, error) {
	if p == nil {
		return 0, nil
	}
	if *p < 1 || *p > 4 {
		return 0, store.InputError("Priority is 1 to 4. Leave it out for none.")
	}
	return *p, nil
}

func (s *service) addTask(ctx context.Context, u *core.User, in taskInput) (any, error) {
	if utf8.RuneCountInString(in.Description) > maxDescription {
		return nil, store.InputError("That description is too long.")
	}
	project, err := s.project(ctx, in.Project)
	if err != nil {
		return nil, err
	}
	expected, err := minutesOf(in.Expected)
	if err != nil {
		return nil, err
	}
	return s.create(ctx, u, in.Priority, in.Assignees,
		store.NewTask{Title: in.Title, Body: in.Description, DueDate: in.DueDate, ProjectID: project, Expected: expected})
}

var keyRE = regexp.MustCompile(`(?i)^\s*UP-([1-9][0-9]{0,17})\s*$`)

func (s *service) addSubtask(ctx context.Context, u *core.User, in subtaskInput) (any, error) {
	m := keyRE.FindStringSubmatch(in.Parent)
	if m == nil {
		return nil, store.InputError("Give the parent task's key, such as UP-12.")
	}
	parent, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return nil, store.InputError("Give the parent task's key, such as UP-12.")
	}
	expected, err := minutesOf(in.Expected)
	if err != nil {
		return nil, err
	}
	out, err := s.create(ctx, u, in.Priority, in.Assignees,
		store.NewTask{Title: in.Title, DueDate: in.DueDate, ParentID: parent, Expected: expected})
	if errors.Is(err, store.ErrNotFound) {
		return nil, store.InputError("There is no task " + core.Key(parent) + ", or you cannot see it.")
	}
	return out, err
}

// minutesOf is the expected effort in minutes; nil is none.
func minutesOf(hours *float64) (int, error) {
	if hours == nil {
		return 0, nil
	}
	if !(*hours >= 0 && *hours <= dates.MaxSpan/60) {
		return 0, store.InputError("Expected hours is a number such as 2.5.")
	}
	return int(math.Round(*hours * 60)), nil
}

// create adds a task for u, marked as made by Claude.
func (s *service) create(ctx context.Context, u *core.User, p *int, names []string, n store.NewTask) (any, error) {
	var err error
	if n.Priority, err = priority(p); err != nil {
		return nil, err
	}
	if n.Assignees, err = s.people(ctx, u, names); err != nil {
		return nil, err
	}
	n.Source, n.DedupeWithin = "claude", sameTitle
	id, existed, err := s.createOnce(ctx, u, n)
	if err != nil {
		return nil, err
	}
	t, err := s.store.Get(ctx, u, id)
	if err != nil {
		return nil, err
	}
	if !existed {
		s.app.Log.Info("task added through Claude", "user", u.ID, "task", id)
	}
	out := made{taskRef: ref(t), DueDate: t.DueDate, Priority: t.Priority, Assignees: []string{},
		URL: s.app.Config.BaseURL + "/tasks/" + strconv.FormatInt(id, 10)}
	if t.ParentID != 0 {
		out.Parent = core.Key(t.ParentID)
	}
	for _, a := range t.Assignees {
		out.Assignees = append(out.Assignees, a.Name)
	}
	if existed {
		out.AlreadyExisted = true
		out.Note = "Nothing new was added: you made a task with this title less than a minute ago. " +
			"Its project, people and dates are as shown here."
	}
	return out, nil
}

// createOnce is store.Create, saying whether the task was there already. Ids
// only grow, so one no higher than the last before the call is an old task; the
// lock keeps two calls from both reading the same last id.
func (s *service) createOnce(ctx context.Context, u *core.User, n store.NewTask) (id int64, existed bool, err error) {
	s.adding.Lock()
	defer s.adding.Unlock()
	var last int64
	if err := s.app.RDB.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM tasks`).Scan(&last); err != nil {
		return 0, false, err
	}
	id, err = s.store.Create(ctx, u, n)
	return id, err == nil && id <= last, err
}

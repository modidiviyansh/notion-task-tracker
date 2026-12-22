package jobs

import (
	"context"
	"fmt"
	"strings"

	"updesk/internal/core"
	"updesk/internal/store"
)

const (
	urgentShown = 15 // tasks listed in the morning alert
	digestShown = 8  // tasks listed per section of the digest
	titleShown  = 80 // characters of a title
)

// line is one task in a Chat message. Everything a person typed is escaped, so
// only our own link is a link.
func (s *scheduler) line(t store.Task) string {
	title := []rune(t.Title)
	if len(title) > titleShown {
		title = append(title[:titleShown-1], '…')
	}
	var who []string
	for _, p := range t.Assignees {
		who = append(who, p.Name)
	}
	owner := "no owner"
	if len(who) > 0 {
		owner = strings.Join(who[:min(len(who), 3)], ", ")
		if len(who) > 3 {
			owner += fmt.Sprintf(" +%d", len(who)-3)
		}
	}
	out := fmt.Sprintf("• <%s/tasks/%d|%s> %s (%s)", s.app.Config.BaseURL, t.ID, t.Key(),
		core.ChatEscape(string(title)), core.ChatEscape(owner))
	if t.Overdue {
		out += " - " + t.Delivery
	}
	return out
}

// section writes a heading with the total and the first tasks.
func (s *scheduler) section(b *strings.Builder, heading string, total int, tasks []store.Task) {
	fmt.Fprintf(b, "\n*%s: %d*\n", heading, total)
	for _, t := range tasks {
		b.WriteString(s.line(t) + "\n")
	}
	if more := total - len(tasks); more > 0 && len(tasks) > 0 {
		fmt.Fprintf(b, "and %d more\n", more)
	}
}

// urgentAlert posts the open P1 tasks, if there are any.
func (s *scheduler) urgentAlert(ctx context.Context) error {
	system := store.System()
	counts, err := s.store.Counts(ctx, system, store.Filter{})
	if err != nil || counts.Urgent == 0 {
		return err
	}
	// Focus is ordered by priority, so the P1 tasks come first.
	tasks, _, err := s.store.List(ctx, system, store.Filter{Tab: store.TabFocus, PerPage: urgentShown})
	if err != nil {
		return err
	}
	for i, t := range tasks {
		if t.Priority != 1 {
			tasks = tasks[:i]
			break
		}
	}
	var b strings.Builder
	s.section(&b, "Urgent and open (P1)", counts.Urgent, tasks)
	s.app.Chat(ctx, strings.TrimSpace(b.String()))
	return nil
}

// weeklyDigest posts what shipped this week, what is slipping and what needs an
// owner.
func (s *scheduler) weeklyDigest(ctx context.Context) error {
	system := store.System()
	counts, err := s.store.Counts(ctx, system, store.Filter{})
	if err != nil {
		return err
	}
	list := func(tab store.Tab) ([]store.Task, error) {
		tasks, _, err := s.store.List(ctx, system, store.Filter{Tab: tab, PerPage: digestShown})
		return tasks, err
	}
	shipped, err := list(store.TabShipped)
	if err != nil {
		return err
	}
	slipping, err := list(store.TabSlipping)
	if err != nil {
		return err
	}
	unowned, err := list(store.TabUnowned)
	if err != nil {
		return err
	}
	// Shipped is newest first; keep what was finished since Monday.
	now := s.app.Now().In(s.app.IST)
	monday := core.Stamp(at(now.AddDate(0, 0, -(int(now.Weekday())+6)%7), 0))
	for i, t := range shipped {
		if t.CompletedAt < monday {
			shipped = shipped[:i]
			break
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "*UpDesk weekly digest, %s*\n", now.Format("2 Jan"))
	s.section(&b, "Shipped this week", counts.ShippedThisWeek, shipped)
	s.section(&b, "Slipping", counts.Slipping, slipping)
	s.section(&b, "Needs an owner", counts.Unowned, unowned)
	s.app.Chat(ctx, strings.TrimSpace(b.String()))
	return nil
}

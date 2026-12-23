package jobs

import (
	"context"
	"fmt"
	"strings"

	"updesk/internal/core"
	"updesk/internal/store"
)

const (
	morningShown = 8    // tasks listed per section of the morning summary
	digestShown  = 8    // tasks listed per section of the digest
	titleShown   = 80   // characters of a title
	chatMaxRunes = 4096 // Google Chat text limit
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

// morningSummary posts one Chat message with late tasks, tasks due today,
// tasks with no owner and who is away today, or nothing when all four are empty.
func (s *scheduler) morningSummary(ctx context.Context) error {
	now := s.app.Now().In(s.app.IST)
	today := core.Day(now)
	system := store.System()
	counts, err := s.store.Counts(ctx, system, store.Filter{})
	if err != nil {
		return err
	}
	awayNames, err := s.awayToday(ctx, today)
	if err != nil {
		return err
	}
	if counts.Slipping == 0 && counts.DueToday == 0 && counts.Unowned == 0 && len(awayNames) == 0 {
		return nil
	}

	var late, dueToday, unowned []store.Task
	if counts.Slipping > 0 {
		if late, _, err = s.store.List(ctx, system, store.Filter{Tab: store.TabSlipping, PerPage: morningShown}); err != nil {
			return err
		}
	}
	if counts.DueToday > 0 {
		if dueToday, _, err = s.store.List(ctx, system, store.Filter{Tab: store.TabFocus, DueFrom: today, DueTo: today, PerPage: morningShown}); err != nil {
			return err
		}
	}
	if counts.Unowned > 0 {
		if unowned, _, err = s.store.List(ctx, system, store.Filter{Tab: store.TabUnowned, PerPage: morningShown}); err != nil {
			return err
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "*UpDesk morning summary, %s*\n", now.Format("2 Jan"))
	if counts.Slipping > 0 {
		s.section(&b, "Late", counts.Slipping, late)
	}
	if counts.DueToday > 0 {
		s.section(&b, "Due today", counts.DueToday, dueToday)
	}
	if counts.Unowned > 0 {
		s.section(&b, "Needs an owner", counts.Unowned, unowned)
	}
	if len(awayNames) > 0 {
		const maxAwayShown = 20
		shown := make([]string, 0, min(len(awayNames), maxAwayShown))
		for _, name := range awayNames[:min(len(awayNames), maxAwayShown)] {
			shown = append(shown, core.ChatEscape(name))
		}
		fmt.Fprintf(&b, "\n*Away today: %d*\n%s\n", len(awayNames), strings.Join(shown, ", "))
		if more := len(awayNames) - len(shown); more > 0 {
			fmt.Fprintf(&b, "and %d more\n", more)
		}
	}
	s.app.Chat(ctx, capChat(strings.TrimSpace(b.String())))
	return nil
}

// awayToday lists the names of active people on approved leave today. Never
// reads kind or reason.
func (s *scheduler) awayToday(ctx context.Context, today string) ([]string, error) {
	rows, err := s.app.RDB.QueryContext(ctx, `SELECT DISTINCT p.name
		FROM leave_requests l
		JOIN users p ON p.id = l.user_id
		WHERE l.status = 'approved' AND p.active = 1 AND l.start_date <= ? AND l.end_date >= ?
		ORDER BY p.name COLLATE NOCASE LIMIT 50`, today, today)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func capChat(msg string) string {
	r := []rune(msg)
	if len(r) <= chatMaxRunes {
		return msg
	}
	cut := string(r[:chatMaxRunes-2])
	if idx := strings.LastIndex(cut, "\n"); idx > 0 {
		return cut[:idx] + "\n…"
	}
	return cut + "…"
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

package jobs

import (
	"context"
	"fmt"
	"time"

	"updesk/internal/core"
	"updesk/internal/store"
)

// A job that could not run within this long of its time is skipped.
const maxLate = 6 * time.Hour

type job struct {
	name string
	// slot is the latest time, at or before now (IST), that the job was meant to
	// run; ok is false when there is none today.
	slot func(now time.Time) (at time.Time, ok bool)
	run  func(ctx context.Context) error
	// retry gives the claim back when run fails, so a later tick tries again.
	// Off for Chat: a failed post may still have arrived.
	retry bool
}

type scheduler struct {
	app   *core.App
	store *store.Store
	jobs  []job
}

func newScheduler(app *core.App) *scheduler {
	s := &scheduler{app: app, store: store.New(app)}
	s.jobs = []job{
		{name: "morning", slot: weekdaysAt(9), run: s.morningSummary},
		{name: "digest", slot: fridaysAt(17), run: s.weeklyDigest},
		{name: "backup", slot: everySixHours, retry: true, run: func(ctx context.Context) error {
			_, err := app.Backup(ctx)
			return err
		}},
	}
	return s
}

func at(now time.Time, hour int) time.Time {
	return time.Date(now.Year(), now.Month(), now.Day(), hour, 0, 0, 0, now.Location())
}

func weekdaysAt(hour int) func(time.Time) (time.Time, bool) {
	return func(now time.Time) (time.Time, bool) {
		t := at(now, hour)
		return t, t.Weekday() != time.Saturday && t.Weekday() != time.Sunday && !now.Before(t)
	}
}

func fridaysAt(hour int) func(time.Time) (time.Time, bool) {
	return func(now time.Time) (time.Time, bool) {
		t := at(now, hour)
		return t, t.Weekday() == time.Friday && !now.Before(t)
	}
}

func everySixHours(now time.Time) (time.Time, bool) {
	return at(now, now.Hour()/6*6), true
}

// run is the one scheduler goroutine: it looks at the clock twice a minute.
func (s *scheduler) run(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		s.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// tick runs every job that is due, not too late and not yet claimed.
func (s *scheduler) tick(ctx context.Context) {
	now := s.app.Now().In(s.app.IST)
	for _, j := range s.jobs {
		if ctx.Err() != nil {
			return
		}
		t, ok := j.slot(now)
		if !ok || now.Sub(t) > maxLate {
			continue
		}
		if err := s.runOnce(ctx, j, t.Format("2006-01-02T15:04")); err != nil {
			s.app.Log.Error("job failed", "job", j.name, "error", err)
		}
	}
}

// runOnce claims (job, key) in job_runs before running, so that overlapping
// containers sharing the database run it once.
func (s *scheduler) runOnce(ctx context.Context, j job, key string) (err error) {
	res, err := s.app.DB.ExecContext(ctx, `INSERT INTO job_runs (job, run_key, ran_at) VALUES (?,?,?)
		ON CONFLICT (job, run_key) DO NOTHING`, j.name, key, core.Stamp(s.app.Now()))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
		if err != nil && j.retry {
			// The server may be shutting down: give the claim back regardless.
			if _, derr := s.app.DB.ExecContext(context.WithoutCancel(ctx),
				`DELETE FROM job_runs WHERE job = ? AND run_key = ?`, j.name, key); derr != nil {
				s.app.Log.Error("job claim not released", "job", j.name, "error", derr)
			}
		}
	}()
	return j.run(ctx)
}

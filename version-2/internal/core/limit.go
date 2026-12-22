package core

import (
	"strings"
	"sync"
	"time"
)

const maxKeys = 10000 // per kind

type rule struct {
	n   int
	per time.Duration
}

// limiter is a small in-memory sliding window. It resets on restart. Keys are
// kept by kind (the text before the first ':'), each with its own cap and
// window, so that flooding one kind does not lock out another.
type limiter struct {
	mu    sync.Mutex
	kinds map[string]*bucket
}

type bucket struct {
	hits   map[string][]time.Time
	longer time.Duration // longest window seen for this kind, for sweeping
}

func (l *limiter) allow(now time.Time, key string, rules ...rule) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	kind, _, found := strings.Cut(key, ":")
	if !found {
		kind = "" // unprefixed keys share one, or each would be its own kind
	}
	b := l.kinds[kind]
	if b == nil {
		if l.kinds == nil {
			l.kinds = map[string]*bucket{}
		}
		b = &bucket{hits: map[string][]time.Time{}}
		l.kinds[kind] = b
	}
	for _, r := range rules {
		b.longer = max(b.longer, r.per)
	}
	old := b.hits[key]
	kept := old[:0]
	for _, t := range old {
		if now.Sub(t) < b.longer {
			kept = append(kept, t)
		}
	}
	for _, r := range rules {
		n := 0
		for _, t := range kept {
			if now.Sub(t) < r.per {
				n++
			}
		}
		if n >= r.n {
			b.hits[key] = kept
			return false
		}
	}
	if _, known := b.hits[key]; !known && len(b.hits) >= maxKeys {
		for k, v := range b.hits {
			if len(v) == 0 || now.Sub(v[len(v)-1]) >= b.longer {
				delete(b.hits, k)
			}
		}
		if len(b.hits) >= maxKeys {
			return false
		}
	}
	b.hits[key] = append(kept, now)
	return true
}

// Allow reports whether key may act again: at most n times in the window per.
// An allowed call counts. Prefix keys with your package name ("mcp:12").
func (a *App) Allow(key string, n int, per time.Duration) bool {
	return a.limits.allow(a.Now(), key, rule{n, per})
}

// Command upload is UpDesk's load test: a few people at once, mixing page views,
// searches, task changes, comments and Claude (MCP) calls, then a report of
// errors and latency. It writes to the server it is pointed at, so point it only
// at a throw-away one filled by "updesk seed-demo".
//
//	upload -base http://localhost:8080 -tokens demo-tokens.json -duration 60s
//
// It exits with 1 on any error or when the 95th percentile is over -p95.
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type account struct {
	Email   string `json:"email"`
	Role    string `json:"role"`
	Session string `json:"session"`
	Bearer  string `json:"bearer"`
}

type options struct {
	base     string
	users    int
	duration time.Duration
	think    time.Duration
	accounts []account
}

// The kinds of request, as reported.
const (
	kindPage    = "page view"
	kindTeam    = "team today"
	kindSearch  = "search"
	kindWrite   = "task write"
	kindComment = "comment"
	kindRead    = "claude read"
	kindAdd     = "claude write"
)

var kindsInOrder = []string{kindPage, kindTeam, kindSearch, kindWrite, kindComment, kindRead, kindAdd}

// stats collects every request's outcome.
type stats struct {
	mu      sync.Mutex
	times   map[string][]time.Duration
	errors  map[string]int // by kind
	limited map[string]int // refused by a rate limit, which is not a fault
	reasons map[string]int
}

func newStats() *stats {
	return &stats{times: map[string][]time.Duration{}, errors: map[string]int{}, limited: map[string]int{}, reasons: map[string]int{}}
}

var errLimited = errors.New("rate limited")

func (s *stats) record(kind, what string, took time.Duration, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.times[kind] = append(s.times[kind], took)
	switch {
	case err == nil:
	case errors.Is(err, errLimited):
		s.limited[kind]++
	default:
		s.errors[kind]++
		reason := what + ": " + err.Error()
		if len(s.reasons) < 100 || s.reasons[reason] > 0 {
			s.reasons[reason]++
		}
	}
}

// percentile is the nearest-rank percentile of sorted times.
func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := int(math.Ceil(p/100*float64(len(sorted)))) - 1
	return sorted[min(max(i, 0), len(sorted)-1)]
}

// report prints the table and returns the number of errors and the overall p95.
func (s *stats) report(w io.Writer, ran time.Duration) (failed int, p95 time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ms := func(d time.Duration) string { return fmt.Sprintf("%.1f", float64(d)/float64(time.Millisecond)) }
	fmt.Fprintf(w, "%-13s %9s %7s %8s %9s %9s %9s %9s\n", "kind", "requests", "errors", "limited", "p50 ms", "p95 ms", "p99 ms", "max ms")
	line := func(name string, times []time.Duration, errs, limited int) time.Duration {
		slices.Sort(times)
		fmt.Fprintf(w, "%-13s %9d %7d %8d %9s %9s %9s %9s\n", name, len(times), errs, limited,
			ms(percentile(times, 50)), ms(percentile(times, 95)), ms(percentile(times, 99)), ms(percentile(times, 100)))
		return percentile(times, 95)
	}
	var all []time.Duration
	limited := 0
	for _, kind := range kindsInOrder {
		line(kind, s.times[kind], s.errors[kind], s.limited[kind])
		all = append(all, s.times[kind]...)
		failed += s.errors[kind]
		limited += s.limited[kind]
	}
	p95 = line("all", all, failed, limited)
	if ran > 0 {
		fmt.Fprintf(w, "%.0f requests a second over %s\n", float64(len(all))/ran.Seconds(), ran.Round(time.Second))
	}
	reasons := make([]string, 0, len(s.reasons))
	for r := range s.reasons {
		reasons = append(reasons, r)
	}
	slices.SortFunc(reasons, func(a, b string) int { return s.reasons[b] - s.reasons[a] })
	for _, r := range reasons[:min(len(reasons), 10)] {
		fmt.Fprintf(w, "  %d x %s\n", s.reasons[r], r)
	}
	return failed, p95
}

// visitor is one simulated person.
type visitor struct {
	opt    *options
	who    account
	client *http.Client
	stats  *stats
	rnd    *rand.Rand
	tasks  []string // ids this person can open
	docs   []string
	n      int // makes every new title different
}

var (
	taskLink = regexp.MustCompile(`href="/tasks/([0-9]+)"`)
	docLink  = regexp.MustCompile(`href="/docs/([0-9]+)"`)
	keyIn    = regexp.MustCompile(`UP-[0-9]+`)
	words    = strings.Fields("plan review send draft call check update build fix order print budget invoice site page report library fees")
)

func ids(page string, re *regexp.Regexp) []string {
	var out []string
	for _, m := range re.FindAllStringSubmatch(page, 200) {
		out = append(out, m[1])
	}
	return out
}

func (v *visitor) pick(from []string) string { return from[v.rnd.IntN(len(from))] }

// send makes one request with a session and reads the whole reply.
func (v *visitor) send(ctx context.Context, method, path string, form url.Values) (*http.Response, string, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, v.opt.base+path, body)
	if err != nil {
		return nil, "", err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	// The name depends on whether the server runs in dev mode; send both.
	req.Header.Set("Cookie", "updesk_session="+v.who.Session+"; __Host-updesk_session="+v.who.Session)
	res, err := v.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	return res, string(data), err
}

// timed records one request unless the test ended while it was under way.
func (v *visitor) timed(ctx context.Context, kind, what string, run func() error) {
	start := time.Now()
	err := run()
	if ctx.Err() == nil {
		v.stats.record(kind, what, time.Since(start), err)
	}
}

// view fetches a page that must answer 200, and returns it.
func (v *visitor) view(ctx context.Context, kind, what, path string) (page string) {
	v.timed(ctx, kind, what, func() error {
		res, body, err := v.send(ctx, http.MethodGet, path, nil)
		if err != nil {
			return err
		}
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("status %d", res.StatusCode)
		}
		page = body
		return nil
	})
	return page
}

// submit posts a form, which must redirect without sending us to sign in or
// leaving an error message behind.
func (v *visitor) submit(ctx context.Context, kind, what, path string, form url.Values) {
	v.timed(ctx, kind, what, func() error {
		res, _, err := v.send(ctx, http.MethodPost, path, form)
		if err != nil {
			return err
		}
		if res.StatusCode != http.StatusSeeOther {
			return fmt.Errorf("status %d", res.StatusCode)
		}
		if strings.HasPrefix(res.Header.Get("Location"), "/login") {
			return errors.New("sent to sign in")
		}
		for _, c := range res.Cookies() {
			if c.Name != "updesk_flash" {
				continue
			}
			raw, _ := base64.RawURLEncoding.DecodeString(c.Value)
			if kind, message, ok := strings.Cut(string(raw), "\n"); ok && kind == "error" {
				return errors.New(message)
			}
		}
		return nil
	})
}

// call makes one MCP request and returns the text of its result.
func (v *visitor) call(ctx context.Context, method string, params map[string]any) (string, error) {
	v.n++
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": v.n, "method": method, "params": params})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.opt.base+"/mcp", strings.NewReader(string(raw)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	req.Header.Set("Authorization", "Bearer "+v.who.Bearer)
	res, err := v.client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return "", err
	}
	if res.StatusCode == http.StatusTooManyRequests {
		return "", errLimited
	}
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d", res.StatusCode)
	}
	var reply struct {
		Result *struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return "", errors.New("the reply is not JSON")
	}
	switch {
	case reply.Error != nil:
		return "", errors.New(reply.Error.Message)
	case reply.Result == nil:
		return "", errors.New("no result")
	}
	text := ""
	if len(reply.Result.Content) > 0 {
		text = reply.Result.Content[0].Text
	}
	if reply.Result.IsError {
		if strings.Contains(text, "Wait a minute") {
			return "", errLimited
		}
		return "", errors.New(text)
	}
	return text, nil
}

func (v *visitor) tool(ctx context.Context, kind, name string, args map[string]any) {
	v.timed(ctx, kind, name, func() error {
		_, err := v.reply(ctx, name, args)
		return err
	})
}

// reply calls one tool.
func (v *visitor) reply(ctx context.Context, name string, args map[string]any) (string, error) {
	return v.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
}

// open signs in (by cookie and token) and learns what there is to look at.
func (v *visitor) open(ctx context.Context) {
	v.tasks = ids(v.view(ctx, kindPage, "UpTasks", "/tasks?tab=all"), taskLink)
	v.docs = ids(v.view(ctx, kindPage, "UpDocs", "/docs"), docLink)
	v.timed(ctx, kindRead, "initialize", func() error {
		_, err := v.call(ctx, "initialize", map[string]any{"protocolVersion": "2025-06-18",
			"capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "upload", "version": "1"}})
		return err
	})
}

var pages = []string{"/", "/?view=mine", "/board", "/tasks", "/tasks?tab=focus", "/tasks?tab=mine", "/tasks?tab=upcoming",
	"/tasks?tab=slipping", "/tasks?tab=shipped", "/tasks?tab=all&page=3", "/docs", "/hours", "/leave", "/analytics",
	"/notices", "/links", "/connect", "/tasks/new"}

var adminPages = []string{"/team", "/tasks?tab=unowned", "/hours/approvals", "/leave/approvals"}

// act does one thing, chosen by weight.
func (v *visitor) act(ctx context.Context) {
	v.n++
	switch roll := v.rnd.IntN(100); {
	case roll < 7 && v.who.Role == "admin":
		// The home page as a lead: Team today, the heaviest page.
		v.view(ctx, kindTeam, "team today", "/")
	case roll < 25:
		path := v.pick(pages)
		if v.who.Role == "admin" && v.rnd.IntN(8) == 0 {
			path = v.pick(adminPages)
		}
		name, _, _ := strings.Cut(path, "&")
		v.view(ctx, kindPage, name, path)
	case roll < 42 && len(v.tasks) > 0:
		v.view(ctx, kindPage, "task page", "/tasks/"+v.pick(v.tasks))
	case roll < 47 && len(v.docs) > 0:
		v.view(ctx, kindPage, "doc page", "/docs/"+v.pick(v.docs))
	case roll < 57:
		v.view(ctx, kindSearch, "task search", "/tasks?tab=all&q="+url.QueryEscape(v.pick(words)))
	case roll < 60:
		v.view(ctx, kindSearch, "doc search", "/docs?q="+url.QueryEscape(v.pick(words)+" "+v.pick(words)))
	case roll < 64:
		v.view(ctx, kindSearch, "quick add preview", "/tasks/preview?text="+url.QueryEscape(v.pick(words)+" tomorrow p2"))
	case roll < 71:
		text := fmt.Sprintf("%s %s load %d", v.pick(words), v.pick(words), v.n)
		if v.n%2 == 0 {
			text += " tomorrow p3"
		}
		v.submit(ctx, kindWrite, "quick add", "/tasks/quick", url.Values{"text": {text}})
	case roll < 77 && len(v.tasks) > 0:
		status := v.pick([]string{"todo", "doing", "review"}) // "done" needs hours
		v.submit(ctx, kindWrite, "move", "/tasks/"+v.pick(v.tasks)+"/status", url.Values{"status": {status}, "anyway": {"1"}})
	case roll < 85 && len(v.tasks) > 0:
		v.submit(ctx, kindComment, "comment", "/tasks/"+v.pick(v.tasks)+"/comments",
			url.Values{"body": {"Load test: " + v.pick(words) + " " + strconv.Itoa(v.n)}})
	case roll < 88:
		v.tool(ctx, kindRead, "whoami", map[string]any{})
	case roll < 91:
		v.tool(ctx, kindRead, "list_projects", map[string]any{})
	case roll < 93:
		v.tool(ctx, kindRead, "list_people", map[string]any{})
	case roll < 97:
		v.tool(ctx, kindRead, "find_tasks", map[string]any{"query": v.pick(words)})
	case roll < 99 || len(v.tasks) == 0:
		v.tool(ctx, kindAdd, "add_task", map[string]any{"title": fmt.Sprintf("Claude load %s %d %d", v.pick(words), v.n, v.rnd.IntN(1e9))})
	default:
		v.addSubtask(ctx)
	}
}

// addSubtask picks a top-level task to hang it on: one that was just added.
func (v *visitor) addSubtask(ctx context.Context) {
	text := fmt.Sprintf("Parent for claude %s %d %d", v.pick(words), v.n, v.rnd.IntN(1e9))
	var key string
	v.timed(ctx, kindAdd, "add_task", func() error {
		raw, err := v.reply(ctx, "add_task", map[string]any{"title": text})
		key = keyIn.FindString(raw)
		return err
	})
	if key != "" {
		v.tool(ctx, kindAdd, "add_subtask", map[string]any{"parent": key, "title": "Step " + strconv.Itoa(v.n)})
	}
}

// run drives opt.users people until ctx ends or the duration is up.
func run(ctx context.Context, opt *options) *stats {
	st := newStats()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = opt.users
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ctx, cancel := context.WithTimeout(ctx, opt.duration)
	defer cancel()
	var wg sync.WaitGroup
	for i := range opt.users {
		v := &visitor{opt: opt, who: opt.accounts[i%len(opt.accounts)], client: client, stats: st,
			rnd: rand.New(rand.NewPCG(uint64(i)+1, uint64(time.Now().UnixNano())))}
		wg.Add(1)
		go func() {
			defer wg.Done()
			v.open(ctx)
			for ctx.Err() == nil {
				v.act(ctx)
				select {
				case <-ctx.Done():
				case <-time.After(opt.think):
				}
			}
		}()
	}
	wg.Wait()
	return st
}

func loadAccounts(path, bearer string) ([]account, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var file struct {
		Users []account `json:"users"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for i := range file.Users {
		if bearer != "" {
			file.Users[i].Bearer = bearer
		}
		if file.Users[i].Session == "" || file.Users[i].Bearer == "" {
			return nil, fmt.Errorf("%s: entry %d needs a session and a bearer token", path, i+1)
		}
	}
	if len(file.Users) == 0 {
		return nil, fmt.Errorf("%s: no users", path)
	}
	return file.Users, nil
}

func main() {
	var opt options
	flag.StringVar(&opt.base, "base", "http://localhost:8080", "address of the server under test")
	tokens := flag.String("tokens", "", "tokens file written by updesk seed-demo (required)")
	bearer := flag.String("mcp", "", "use this MCP access token for everyone")
	flag.IntVar(&opt.users, "users", 10, "people at once")
	flag.DurationVar(&opt.duration, "duration", time.Minute, "how long to run")
	flag.DurationVar(&opt.think, "think", 100*time.Millisecond, "pause between one person's requests")
	limit := flag.Duration("p95", 300*time.Millisecond, "fail when the overall 95th percentile is above this")
	flag.Parse()
	if *tokens == "" || opt.users < 1 {
		flag.Usage()
		os.Exit(2)
	}
	opt.base = strings.TrimRight(opt.base, "/")
	accounts, err := loadAccounts(*tokens, *bearer)
	if err != nil {
		fmt.Fprintln(os.Stderr, "upload:", err)
		os.Exit(2)
	}
	opt.accounts = accounts

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	start := time.Now()
	failed, p95 := run(ctx, &opt).report(os.Stdout, time.Since(start))
	if failed > 0 || p95 > *limit {
		fmt.Printf("FAIL: %d errors, p95 %s (limit %s)\n", failed, p95.Round(time.Millisecond), *limit)
		os.Exit(1)
	}
	fmt.Println("PASS")
}

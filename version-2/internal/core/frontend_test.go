package core_test

import (
	"math"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"updesk/internal/core/coretest"
)

// The shared scripts, run against a pretend page. Skipped without node.
func TestScripts(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	if out, err := exec.Command(node, "testdata/scripts.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// A release that changes only a feature's file must still rotate the cache.
func TestServiceWorkerVersionCoversFeatureFiles(t *testing.T) {
	worker := func(css string) string {
		env := coretest.New(t)
		env.Static("feature", fstest.MapFS{"feature.css": {Data: []byte(css)}})
		return env.Get(nil, "/sw.js").Body.String()
	}
	if worker("a{}") == worker("b{}") {
		t.Error("the service worker ignores feature files")
	}
}

type rgb [3]float64

func colour(t *testing.T, hex string) (c rgb) {
	t.Helper()
	hex = strings.TrimPrefix(hex, "#")
	if len(hex) == 3 {
		hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
	}
	for i := range c {
		n, err := strconv.ParseUint(hex[2*i:2*i+2], 16, 8)
		if err != nil {
			t.Fatal(hex, err)
		}
		c[i] = float64(n)
	}
	return c
}

func mix(a rgb, share float64, b rgb) (c rgb) {
	for i := range c {
		c[i] = a[i]*share + b[i]*(1-share)
	}
	return c
}

func contrast(a, b rgb) float64 {
	lum := func(c rgb) float64 {
		for i, v := range c {
			if v /= 255; v <= .04045 {
				c[i] = v / 12.92
			} else {
				c[i] = math.Pow((v+.055)/1.055, 2.4)
			}
		}
		return .2126*c[0] + .7152*c[1] + .0722*c[2]
	}
	x, y := lum(a), lum(b)
	return (max(x, y) + .05) / (min(x, y) + .05)
}

func TestContrast(t *testing.T) {
	raw, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(raw)
	find := func(pattern, in string) string {
		t.Helper()
		m := regexp.MustCompile(pattern).FindStringSubmatch(in)
		if m == nil {
			t.Fatalf("app.css: nothing matches %s", pattern)
		}
		return m[1]
	}
	percent := func(pattern string) float64 {
		n, err := strconv.Atoi(find(pattern, css))
		if err != nil {
			t.Fatal(err)
		}
		return float64(n) / 100
	}
	border := percent(`input, select, textarea \{[^}]*?color-mix\(in srgb, var\(--text\) (\d+)%`)
	pill := percent(`\.pill \{[^}]*?color-mix\(in srgb, var\(--c\) (\d+)%`)
	strong := percent(`\.p1 \{ background: color-mix\(in srgb, var\(--c\) (\d+)%`)
	under := find(`\.pill \{[^}]*?color-mix\(in srgb, var\(--c\) \d+%, (transparent|var\(--surface\))\)`, css)

	palette := map[string]string{}
	for _, m := range regexp.MustCompile(`--([a-z0-9-]+): (#[0-9a-f]+)`).FindAllStringSubmatch(find(`(?s):root \{(.*?)\}`, css), -1) {
		palette["var(--"+m[1]+")"] = m[2]
	}
	for theme, block := range map[string]string{
		"light": find(`(?s):root \{(.*?)\}`, css),
		"dark":  find(`(?s):root\[data-theme="dark"\] \{(.*?)\}`, css),
	} {
		token := func(name string) rgb {
			v := find(`--`+name+`: ([^;]+);`, block)
			if p, ok := palette[v]; ok {
				v = p
			}
			return colour(t, v)
		}
		page, card, text := token("bg"), token("surface"), token("text")
		line := mix(text, border, card)
		for where, behind := range map[string]rgb{"card": card, "page": page} {
			if got := contrast(line, behind); got < 3 {
				t.Errorf("%s: field border on the %s is %.2f:1", theme, where, got)
			}
		}
		for _, name := range []string{"muted", "ok", "warn", "bad", "info"} {
			c, share := token(name), pill
			if name == "bad" {
				share = strong
			}
			behind := card
			if under == "transparent" {
				behind = page // the worst place a see-through pill sits
			}
			if got := contrast(c, mix(c, share, behind)); got < 4.5 {
				t.Errorf("%s: %s pill is %.2f:1", theme, name, got)
			}
		}
	}
}

// On a phone a title or an edit form in a row wraps instead of being squeezed.
func TestRowsWrapBeforeSqueezing(t *testing.T) {
	raw, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{".list-row > .grow { flex-basis: 140px; }", ".list-row > form.grow { flex-basis: 240px; }",
		"form.row > .key { white-space: normal; overflow-wrap: anywhere; min-width: 0; }",
		".side .side-close { display: none; color: #f3efe6;"} {
		if !strings.Contains(string(raw), rule) {
			t.Errorf("app.css lost %q", rule)
		}
	}
}

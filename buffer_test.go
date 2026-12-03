package simplestats

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const testHash = "0123456789abcdef0123456789abcdef"

// minute is 2026-12-01 10:00:00 UTC, the start of a minute.
const minute int64 = 1_796_119_200

func buffered(b *pageViewBuffer) []view {
	b.seal()

	var views []view
	for _, pending := range b.pending {
		views = append(views, pending.views...)
	}

	return views
}

func TestViewsAreAggregatedPerVisitorMinuteAndPage(t *testing.T) {
	b := newPageViewBuffer()

	b.record(testHash, "/a", minute+1)
	b.record(testHash, "/b?ref=x", minute+20)
	b.record(testHash, "/a/", minute+59)
	b.record(testHash, "/b", minute+60)
	// The repeat of the visitor's last page does not count.
	b.record(testHash, "/b#top", minute+61)

	want := []view{
		{H: testHash, T: minute, N: 2, P: "/a"},
		{H: testHash, T: minute, N: 1, P: "/b"},
		{H: testHash, T: minute + 60, N: 1, P: "/b"},
	}
	if got := buffered(b); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

func TestViewsAreCappedPerVisitorAndDay(t *testing.T) {
	b := newPageViewBuffer()

	for i := int64(0); i < 150; i++ {
		b.record(testHash, fmt.Sprintf("/p%d", i%2), minute+i)
	}

	counted := 0
	for _, v := range buffered(b) {
		counted += v.N
	}
	if counted != 100 {
		t.Fatalf("counted %d views, want 100", counted)
	}

	b.pending = nil
	b.record(testHash, "/p0", minute+secondsPerDay)
	if got := buffered(b); len(got) != 1 || got[0] != (view{H: testHash, T: minute + secondsPerDay, N: 1, P: "/p0"}) {
		t.Fatalf("the next day must count again, got %v", got)
	}
}

func TestTheBufferIsBounded(t *testing.T) {
	b := newPageViewBuffer()

	for i := range 10_050 {
		b.record(fmt.Sprintf("%032x", i), "/", minute)
	}

	if got := len(b.entries); got != maxBufferedEntries {
		t.Fatalf("got %d entries, want %d", got, maxBufferedEntries)
	}
}

func TestLargeBuffersAreSplitIntoBatchesWithTheirOwnIDs(t *testing.T) {
	b := newPageViewBuffer()

	for i := range 2500 {
		b.record(fmt.Sprintf("%032x", i), "/"+strings.Repeat("a", i%200), minute)
	}
	b.seal()

	total := 0
	for _, pending := range b.pending {
		encoded, _ := json.Marshal(pending.views)
		if len(pending.views) > maxBatchEntries || len(encoded) > maxBatchBytes {
			t.Fatalf("got a batch of %d views and %d bytes", len(pending.views), len(encoded))
		}
		total += len(pending.views)
	}
	if total != 2500 || len(b.pending) < 3 {
		t.Fatalf("got %d views in %d batches", total, len(b.pending))
	}
	if b.pending[0].id == b.pending[1].id || len(b.pending[0].id) != 36 {
		t.Fatalf("got batch ids %q and %q", b.pending[0].id, b.pending[1].id)
	}
}

func TestPagesAreCleanedLikeTheBackendDoes(t *testing.T) {
	b := newPageViewBuffer()

	b.record(testHash, "relative", minute)
	b.record(testHash, "/logo.png", minute)
	b.record("", "/a", minute)
	b.record(fmt.Sprintf("%065d", 0), "/a", minute)

	if got := buffered(b); len(got) != 0 {
		t.Fatalf("got %v", got)
	}

	b.record(testHash, "/"+strings.Repeat("a", 300), minute)
	if got := buffered(b); len(got) != 1 || len(got[0].P) != maxPageLength {
		t.Fatalf("got %v", got)
	}
}

func TestPauseAnswersAreReadLeniently(t *testing.T) {
	cases := map[string]struct {
		seconds int64
		ok      bool
	}{
		`{"pause": 60}`:   {60, true},
		`{"pause": "60"}`: {60, true},
		`{"pause": 0}`:    {0, false},
		`{"pause": null}`: {0, false},
		`{"accepted": 1}`: {0, false},
		`not json`:        {0, false},
	}

	for body, want := range cases {
		seconds, ok := pauseSeconds([]byte(body))
		if ok != want.ok || (ok && seconds != want.seconds) {
			t.Errorf("%s: got %d, %v", body, seconds, ok)
		}
	}
}

func TestSkipHintsCoverTheRefererAndItsParentDomains(t *testing.T) {
	if got := skipCandidates("referer", "a.shop.spam.example"); !reflect.DeepEqual(got, []string{"a.shop.spam.example", "shop.spam.example", "spam.example"}) {
		t.Errorf("got %v", got)
	}
	if got := skipCandidates("referer", "localhost"); len(got) != 0 {
		t.Errorf("got %v", got)
	}

	invalid := []map[string]any{
		{"type": "ip", "value": "1.2.3.4", "ttl": float64(60)},
		{"type": "referer", "value": "spam.example"},
		{"type": "referer", "value": "spam.example", "ttl": float64(0)},
		{"type": "referer", "value": "", "ttl": float64(60)},
	}
	for _, rule := range invalid {
		if _, _, _, ok := parseSkipRule(rule); ok {
			t.Errorf("accepted %v", rule)
		}
	}

	kind, value, ttl, ok := parseSkipRule(map[string]any{"type": "referer", "value": "spam.example", "ttl": "60"})
	if !ok || kind != "referer" || value != "spam.example" || ttl.Seconds() != 60 {
		t.Errorf("got %s %s %s %v", kind, value, ttl, ok)
	}

	_, _, ttl, _ = parseSkipRule(map[string]any{"type": "referer", "value": "spam.example", "ttl": float64(30 * 86_400)})
	if ttl != maxSkipTTL {
		t.Errorf("the ttl is capped at a week, got %s", ttl)
	}
}

func TestThePHPURLEncodingOfTheUserAgent(t *testing.T) {
	if got := phpURLEncode("Mozilla/5.0 (X11; Linux x86_64) *~"); got != "Mozilla%2F5.0+%28X11%3B+Linux+x86_64%29+%2A%7E" {
		t.Fatalf("got %q", got)
	}
}

func TestPathsAreComparedLikeRequestIs(t *testing.T) {
	cases := map[string]string{
		"/":             "/",
		"":              "/",
		"/admin/users/": "admin/users",
		"/caf%C3%A9":    "café",
		"/100%":         "100%",
		"/%zz":          "%zz",
	}

	for path, want := range cases {
		if got := matchPath(path); got != want {
			t.Errorf("matchPath(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestExceptPatternsMatchLikeStrIs(t *testing.T) {
	c := &Client{except: compilePatterns([]string{"admin*", "/", "/docs/"})}

	for path, want := range map[string]bool{
		"admin":       true,
		"admin/users": true,
		"administer":  true,
		"blog/admin":  false,
		"/":           true,
		"docs":        true,
		"docs/intro":  false,
	} {
		if got := c.excluded(path); got != want {
			t.Errorf("excluded(%q) = %v, want %v", path, got, want)
		}
	}
}

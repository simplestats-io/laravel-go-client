package rules

import (
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

// The value php-client, the backend and the other clients are tested against. Any change of it
// splits every visitor of the day: it is a breaking change.
const fixedVisitorHash = "a1f61d33f4153f43f79c0a0fdd6a5690"

func TestTheVisitorHashIsByteIdenticalToTheOtherClients(t *testing.T) {
	got := VisitorHash("203.0.113.50", "Mozilla/5.0 (Macintosh)", "2026-12-01", "base64:fixed-test-key")
	if got != fixedVisitorHash {
		t.Fatalf("VisitorHash() = %q, want %q", got, fixedVisitorHash)
	}

	if VisitorHash("", "", "2026-12-01", "salt") == VisitorHash("", "x", "2026-12-01", "salt") {
		t.Fatal("the user agent must change the hash")
	}
}

func TestHostReducesAValueToItsBareLowercasedHost(t *testing.T) {
	cases := map[string]string{
		"https://www.Example.com/path?x=1": "example.com",
		"example.com":                      "example.com",
		"WWW.example.com":                  "example.com",
		"https://docs.example.com":         "docs.example.com",
		"https://app.www.example.com":      "app.www.example.com",
		"http://localhost:8000/x":          "localhost",
		"https://MÜNCHEN.de":               "münchen.de",
		"https://user:pass@example.com/":   "example.com",
		"http://[::1]:8000/":               "::1",
		"":                                 "",
		"0":                                "",
	}

	for value, want := range cases {
		if got := Host(value); got != want {
			t.Errorf("Host(%q) = %q, want %q", value, got, want)
		}
	}
}

func TestOnlyTheExactOwnHostIsOwn(t *testing.T) {
	cases := []struct {
		value string
		own   []string
		want  bool
	}{
		{"https://example.com/a", []string{"https://example.com"}, true},
		{"www.example.com", []string{"https://example.com"}, true},
		{"https://shop.example.org", []string{"https://example.com", "shop.example.org"}, true},
		{"https://docs.example.com", []string{"https://example.com"}, false},
		{"https://notexample.com", []string{"https://example.com"}, false},
		{"https://example.com", []string{""}, false},
		{"", []string{"https://example.com"}, false},
		{"https://example.com", nil, false},
	}

	for _, c := range cases {
		if got := IsOwnHost(c.value, c.own); got != c.want {
			t.Errorf("IsOwnHost(%q, %q) = %v, want %v", c.value, c.own, got, c.want)
		}
	}
}

func TestPagePathNormalizesPagePaths(t *testing.T) {
	pages := map[string]string{
		"/":                           "/",
		"/pricing":                    "/pricing",
		"/pricing/":                   "/pricing",
		"/pricing//":                  "/pricing/",
		"/Blog/Hello":                 "/Blog/Hello",
		"/daily/accept-json":          "/daily/accept-json",
		"/daily/pin-to-a-commit-hash": "/daily/pin-to-a-commit-hash",
		"/daily/holding-you-back":     "/daily/holding-you-back",
		"/events/laracon-conf":        "/events/laracon-conf",
		"/files.zip/overview":         "/files.zip/overview",
	}

	for path, want := range pages {
		if got, ok := PagePath(path); !ok || got != want {
			t.Errorf("PagePath(%q) = %q, %v, want %q", path, got, ok, want)
		}
	}

	for _, path := range []string{"/report.pdf", "/IMAGE.PNG", "/build/app.js.map", "/.env", "/assets/feed.xml", "/deploy.sh/", "logo.svg"} {
		if got, ok := PagePath(path); ok {
			t.Errorf("PagePath(%q) = %q, want no page", path, got)
		}
	}
}

func headers(pairs ...string) http.Header {
	h := http.Header{}
	for i := 0; i < len(pairs); i += 2 {
		h.Add(pairs[i], pairs[i+1])
	}

	return h
}

func browserWith(pairs ...string) http.Header {
	h := headers("Sec-Fetch-Dest", "document", "Sec-Fetch-Mode", "navigate", "Accept", "text/html")
	for i := 0; i < len(pairs); i += 2 {
		h.Set(pairs[i], pairs[i+1])
	}

	return h
}

func TestABrowserNavigationToAnHTMLPageIsAPageView(t *testing.T) {
	if !QualifiesAsPageView("GET", 200, "text/html; charset=UTF-8", browserWith()) {
		t.Error("a GET of an HTML page must count")
	}
	if !QualifiesAsPageView("get", 200, "TEXT/HTML", browserWith()) {
		t.Error("method and content type are case-insensitive")
	}
}

func TestRequestsThatAreNoPageViewDoNotCount(t *testing.T) {
	cases := []struct {
		name        string
		method      string
		status      int
		contentType string
		headers     http.Header
	}{
		{"post", "POST", 200, "text/html", browserWith()},
		{"json", "GET", 200, "application/json", browserWith()},
		{"not found", "GET", 404, "text/html", browserWith()},
		{"redirect", "GET", 302, "text/html", browserWith()},
		{"no content", "GET", 204, "text/html", browserWith()},
		{"reset content", "GET", 205, "text/html", browserWith()},
		{"image request", "GET", 200, "text/html", browserWith("Sec-Fetch-Dest", "image")},
		{"fetch request", "GET", 200, "text/html", browserWith("Sec-Fetch-Dest", "empty")},
		{"speculation rules prefetch", "GET", 200, "text/html", browserWith("Sec-Purpose", "prefetch;prerender")},
		{"legacy prefetch", "GET", 200, "text/html", browserWith("Purpose", "prefetch")},
		{"firefox prefetch", "GET", 200, "text/html", browserWith("X-Moz", "prefetch")},
		{"304 with a non html type", "GET", 304, "application/json", browserWith()},
	}

	for _, c := range cases {
		if QualifiesAsPageView(c.method, c.status, c.contentType, c.headers) {
			t.Errorf("%s must not count", c.name)
		}
	}
}

func TestANotModifiedResponseWithoutOrWithAnHTMLTypeCounts(t *testing.T) {
	for _, contentType := range []string{"", "text/html"} {
		if !QualifiesAsPageView("GET", 304, contentType, browserWith()) {
			t.Errorf("a 304 with %q must count", contentType)
		}
	}
}

func TestBrowsersWithoutSecFetchHeadersAreJudgedByWhatTheyAccept(t *testing.T) {
	if !IsDocumentRequest(headers("Accept", "text/html,application/xhtml+xml")) {
		t.Error("an HTML accept header is a document request")
	}
	if IsDocumentRequest(headers("Accept", "text/html", "X-Requested-With", "XMLHttpRequest")) {
		t.Error("an XHR is no document request")
	}
	if IsDocumentRequest(headers("Accept", "*/*")) || IsDocumentRequest(http.Header{}) {
		t.Error("without text/html it is no document request")
	}
	if !IsDocumentRequest(headers("Sec-Fetch-Dest", "document", "Sec-Fetch-Dest", "image")) {
		t.Error("only the first Sec-Fetch-Dest counts")
	}
}

func TestAModernChromeWithoutSecFetchModeIsInconsistent(t *testing.T) {
	chrome := "Mozilla/5.0 Chrome/120.0.0.0 Safari/537.36"

	if !HasInconsistentBrowserHeaders(chrome, http.Header{}) {
		t.Error("Chrome 120 without Sec-Fetch-Mode is inconsistent")
	}
	if HasInconsistentBrowserHeaders(chrome, headers("Sec-Fetch-Mode", "navigate")) {
		t.Error("Chrome 120 with Sec-Fetch-Mode is consistent")
	}
	for _, userAgent := range []string{
		"Mozilla/5.0 Chrome/79.0 Safari/537.36",
		"Mozilla/5.0 (Macintosh) Version/17.0 Safari/605.1.15",
		"Mozilla/5.0 Gecko/20100101 Firefox/120.0",
	} {
		if HasInconsistentBrowserHeaders(userAgent, http.Header{}) {
			t.Errorf("%q is not checked", userAgent)
		}
	}
}

func TestTrackingCodesTakeTheFirstNonEmptyAlias(t *testing.T) {
	query := url.Values{
		"utm_source":   {""},
		"ref":          {"newsletter"},
		"adGroup":      {"brand"},
		"adGroupId":    {"42"},
		"utm_campaign": {"bf"},
	}

	got := ResolveTrackingCodes(query, DefaultTrackingCodes())
	want := map[string]string{"source": "newsletter", "medium": "brand", "campaign": "bf"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestTrackingCodesNeverReadTheRefererFromTheQuery(t *testing.T) {
	got := ResolveTrackingCodes(url.Values{"referer": {"google.com"}, "referrer": {"google.com"}}, DefaultTrackingCodes())
	if _, ok := got["source"]; ok {
		t.Fatalf("got %v, want no source", got)
	}
}

func TestTrackingCodesIgnoreEmptyAndArrayValuesAndKeepTheLastValue(t *testing.T) {
	got := ResolveTrackingCodes(url.Values{"utm_source[]": {"x"}, "ref": {"0"}, "utm_medium": {"cpc"}}, DefaultTrackingCodes())
	if _, ok := got["source"]; ok || got["medium"] != "cpc" {
		t.Fatalf("got %v", got)
	}

	got = ResolveTrackingCodes(url.Values{"utm_source": {"x", "y"}}, DefaultTrackingCodes())
	if got["source"] != "y" {
		t.Fatalf("got %v, want the last value", got)
	}

	got = ResolveTrackingCodes(url.Values{"src": {"x"}}, TrackingCodeAliases{"source": {"src"}})
	if !reflect.DeepEqual(got, map[string]string{"source": "x"}) {
		t.Fatalf("got %v", got)
	}
}

func TestBotsAreDetectedByTheHeuristic(t *testing.T) {
	cases := map[string]bool{
		"Mozilla/5.0 (compatible; bingbot/2.0; +http://www.bing.com/bingbot.htm)":             true,
		"Mozilla/5.0 (compatible; Yahoo! Slurp; http://help.yahoo.com/help/us/ysearch/slurp)": true,
		"Wget/1.21.4":             true,
		"Go-http-client/2.0":      true,
		"facebookexternalhit/1.1": true,
		"MyScraper/1.0":           true,
		"Googlebot/2.1 (+http://www.google.com/bot.html)":                          true,
		"Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)": true,
		"curl/8.4.0":             true,
		"python-requests/2.31.0": true,
		"okhttp/4.12.0":          true,
		"axios/1.7.2":            true,
		"node-fetch/1.0 (+https://github.com/bitinn/node-fetch)": true,
		"Java/17.0.2": true,
		"Mozilla/5.0 (compatible; UptimeRobot/2.0; http://www.uptimerobot.com/)":                                                   true,
		"Slackbot-LinkExpanding 1.0 (+https://api.slack.com/robots)":                                                               true,
		"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/120.0.0.0 Safari/537.36":            true,
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36 HEADLESS": true,
		"": true,
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36":                               false,
		"Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1":       false,
		"Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 [FBAN/FBIOS;FBAV/440.0.0.0]":     false,
		"Opera/9.80 (Windows NT 6.1) Presto/2.12.388 Version/12.18":                                                                                     false,
		"Mozilla/5.0 (X11; Linux x86_64; rv:128.0) Gecko/20100101 Firefox/128.0":                                                                        false,
		"Mozilla/5.0 (Linux; Android 10; CUBOT_X30) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36":                       false,
		"Mozilla/5.0 (Linux; Android 11; CUBOT C30 Build/RP1A.200720.011) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36": false,
		"MyApp/2.3.1 CFNetwork/1474 Darwin/23.0.0":                                  false,
		"Dalvik/2.1.0 (Linux; U; Android 13; Pixel 7 Build/TQ3A.230805.001)":        false,
		"Mozilla/5.0 (compatible; MadeUpBot/1.0; +https://example.com/bot)":         true,
		"Mozilla/5.0 (compatible; Applebot/0.1; +http://www.apple.com/go/applebot)": true,
		"Mozilla/5.0 (compatible; bot)":                                             true,
	}

	for userAgent, want := range cases {
		if got := IsBot(userAgent); got != want {
			t.Errorf("IsBot(%q) = %v, want %v", userAgent, got, want)
		}
	}
}

func TestOversizedUserAgentsAreBots(t *testing.T) {
	browser := "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"

	if !IsBot(browser + " " + strings.Repeat("x", MaxUserAgentLength)) {
		t.Error("a user agent over 1024 bytes is a bot")
	}
	if IsBot(browser) {
		t.Error("the browser itself is no bot")
	}
}

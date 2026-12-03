package simplestats

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"github.com/simplestats-io/laravel-go-client/internal/rules"
)

// The beacon is a 1x1 pixel for pages that never reach the app (static caches, marketing sites,
// SPAs on another domain) and a script next to it that requests the pixel on every navigation.
// The visit itself is tracked by the Track middleware, which recognizes the pixel's path.

var pixel = []byte{
	0x47, 0x49, 0x46, 0x38, 0x39, 0x61, 0x01, 0x00, 0x01, 0x00, 0x80, 0x00, 0x00, 0x00, 0x00, 0x00,
	0xff, 0xff, 0xff, 0x21, 0xf9, 0x04, 0x01, 0x00, 0x00, 0x00, 0x00, 0x2c, 0x00, 0x00, 0x00, 0x00,
	0x01, 0x00, 0x01, 0x00, 0x00, 0x02, 0x01, 0x44, 0x00, 0x3b,
}

//go:embed beacon.js
var beaconScript string

// registerBeacon adds the pixel to the first configured middleware group (it only works with
// the tracking middleware on it) and the script outside of any group (loading it must never
// count as a visit).
func (c *Client) registerBeacon(app *laravel.Registrar) {
	path := c.config.beaconPath()
	if !c.config.Beacon.Enabled || path == "" {
		return
	}

	pixelPath := "/" + path
	scriptPath := pixelPath + ".js"

	if groups := c.config.groups(); len(groups) > 0 && groups[0] == "api" {
		// The api group is prefixed with /api; the beacon keeps its plain path instead and gets
		// the tracking middleware directly.
		app.Bare(func(route *routing.Router, _ *config.Config) {
			route.Middleware(Track{}).Get(pixelPath, servePixel).Name("simplestats.beacon")
		})
	} else {
		app.Web(func(route *routing.Router, _ *config.Config) {
			route.Get(pixelPath, servePixel).Name("simplestats.beacon")
		})
	}

	app.Bare(func(route *routing.Router, _ *config.Config) {
		route.Get(scriptPath, c.serveScript).Name("simplestats.beacon.script")
	})
}

func servePixel(*web.Request) *web.Response {
	res := &web.Response{Status: http.StatusOK, Header: http.Header{}, Body: pixel}
	res.Header.Set("Content-Type", "image/gif")
	res.Header.Set("Cache-Control", "no-store")

	return res
}

// serveScript takes the fallback endpoint from APP_URL, never from the request's Host header:
// the script is publicly cacheable, so one forged request could point every visitor's pings
// elsewhere.
func (c *Client) serveScript(r *web.Request) *web.Response {
	endpoint := strings.TrimRight(config.From(r).App.URL, "/") + "/" + c.config.beaconPath()
	fallback, _ := json.Marshal(endpoint)

	res := web.Text(strings.ReplaceAll(beaconScript, "__FALLBACK_ENDPOINT__", string(fallback)))
	res.Header.Set("Content-Type", "application/javascript; charset=utf-8")
	res.Header.Set("Cache-Control", "public, max-age=3600")

	return res
}

// beaconContext is what a request to the pixel tells about the page it was embedded in.
type beaconContext struct {
	// page is the embedding page, from the Referer (a same-origin referer carries the full url).
	page string
	// query is the embedding page's query, the source of tracking codes without JavaScript.
	query url.Values
	// hotlinked marks a pixel embedded on a foreign site: the request must not count at all.
	hotlinked bool
}

func (c *Client) beaconContextOf(info *requestInfo, ownDomains []string) *beaconContext {
	path := c.config.beaconPath()
	if !c.config.Beacon.Enabled || path == "" || strings.Trim(info.path, "/") != path {
		return nil
	}

	referer := info.header("Referer")

	// A missing referer still is a page view, only of an unknown page. A cross-site request
	// without one cannot be verified, counting it would let any site embed the pixel.
	if referer == "" {
		return &beaconContext{hotlinked: info.header("Sec-Fetch-Site") == "cross-site"}
	}

	if !rules.IsOwnHost(referer, ownDomains) || c.isCookielessCrossSiteSession(info, referer) {
		return &beaconContext{hotlinked: true}
	}

	parsed, err := url.Parse(referer)
	if err != nil {
		return &beaconContext{}
	}

	page := parsed.EscapedPath()
	if page == "" {
		page = "/"
	}

	query, _ := url.ParseQuery(parsed.RawQuery)

	return &beaconContext{page: page, query: query}
}

// isCookielessCrossSiteSession: a site on another registrable domain never sends the app's
// session cookie, so in session mode every ping would start a fresh session and count as a new
// visitor. Dropping those undercounts instead, until the tracking storage is switched to cache.
func (c *Client) isCookielessCrossSiteSession(info *requestInfo, referer string) bool {
	return c.config.TrackingStorage != CacheStorage && isCrossSite(info, referer) && !info.hasSessionCookie
}

// isCrossSite: browsers without Sec-Fetch-Site fall back to comparing hosts, which also treats
// sibling subdomains as cross-site and only costs their first, still cookieless ping.
func isCrossSite(info *requestInfo, referer string) bool {
	if values, ok := info.headers["Sec-Fetch-Site"]; ok && len(values) > 0 {
		return values[0] == "cross-site"
	}

	return rules.Host(referer) != rules.Host(info.host)
}

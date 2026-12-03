package rules

import (
	"net/http"
	"strings"
)

// QualifiesAsPageView is the full header and status rule for a plain page request, for callers
// that only see headers and status. Framework specific signals (Inertia, htmx, ...) are left to
// the caller.
func QualifiesAsPageView(method string, status int, contentType string, headers http.Header) bool {
	return strings.EqualFold(method, http.MethodGet) &&
		!IsSpeculative(headers) &&
		IsDocumentRequest(headers) &&
		IsPageResponse(status, contentType)
}

// IsSpeculative reports a prefetch or prerender of a page the visitor may never see.
func IsSpeculative(headers http.Header) bool {
	secPurpose := headers.Get("Sec-Purpose")

	return strings.Contains(secPurpose, "prefetch") ||
		strings.Contains(secPurpose, "prerender") ||
		headers.Get("Purpose") == "prefetch" ||
		headers.Get("X-Moz") == "prefetch"
}

// IsDocumentRequest reports a top-level navigation. Browsers without Sec-Fetch headers (old
// ones, plain HTTP clients) are judged by what they accept.
func IsDocumentRequest(headers http.Header) bool {
	if values, ok := headers["Sec-Fetch-Dest"]; ok && len(values) > 0 {
		return values[0] == "document"
	}

	return headers.Get("X-Requested-With") != "XMLHttpRequest" &&
		strings.Contains(headers.Get("Accept"), "text/html")
}

// HasInconsistentBrowserHeaders reports a modern Chrome user agent without Sec-Fetch-Mode:
// Chromium sends Sec-Fetch headers with every request since v76, so that is a script with a
// faked user agent. Safari and Firefox are not checked, their Sec-Fetch support arrived late and
// is less consistent.
func HasInconsistentBrowserHeaders(userAgent string, headers http.Header) bool {
	version, ok := chromeMajorVersion(userAgent)
	if !ok || version < 80 {
		return false
	}

	values, present := headers["Sec-Fetch-Mode"]

	return !present || len(values) == 0
}

// IsPageResponse reports a response that shows a page. A 304 makes the browser show its cached
// copy and may carry no Content-Type.
func IsPageResponse(status int, contentType string) bool {
	if status == http.StatusNotModified {
		return contentType == "" || IsHTML(contentType)
	}

	return IsSuccessfulStatus(status) && IsHTML(contentType)
}

// IsSuccessfulStatus is a 2xx that shows content (no 204 and 205).
func IsSuccessfulStatus(status int) bool {
	return status >= 200 && status <= 299 && status != http.StatusNoContent && status != http.StatusResetContent
}

// IsHTML reports an HTML content type.
func IsHTML(contentType string) bool {
	return strings.HasPrefix(strings.ToLower(contentType), "text/html")
}

// chromeMajorVersion reads the first Chrome/<digits> like PHP's /Chrome\/(\d+)/.
func chromeMajorVersion(userAgent string) (int, bool) {
	rest := userAgent
	for {
		index := strings.Index(rest, "Chrome/")
		if index < 0 {
			return 0, false
		}
		rest = rest[index+len("Chrome/"):]

		digits := 0
		for digits < len(rest) && isASCIIDigit(rest[digits]) {
			digits++
		}

		if digits > 0 {
			version := 0
			for i := 0; i < digits && i < 9; i++ {
				version = version*10 + int(rest[i]-'0')
			}

			return version, true
		}
	}
}

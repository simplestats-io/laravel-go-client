package rules

import "strings"

// Host reduces a url, host or source value to its bare, lowercased host without a leading
// "www.". Subdomains are kept. It returns "" when no host can be derived.
func Host(value string) string {
	if value == "" || value == "0" {
		return ""
	}

	host := strings.ToLower(parseHost(value))

	return strings.TrimPrefix(host, "www.")
}

// IsOwnHost reports whether value has exactly one of the own domains' hosts. A subdomain
// (docs.my-app.com) may be a separate property whose traffic to the app is a legitimate
// referer, so it does not count as own.
func IsOwnHost(value string, ownDomains []string) bool {
	host := Host(value)
	if host == "" {
		return false
	}

	for _, domain := range ownDomains {
		if Host(domain) == host {
			return true
		}
	}

	return false
}

// parseHost mirrors PHP's parse_url(PHP_URL_HOST) with the https:// retry for scheme-less
// values.
func parseHost(value string) string {
	rest := value
	if index := strings.Index(value, "://"); index >= 0 && isScheme(value[:index]) {
		rest = value[index+3:]
	} else {
		rest = strings.TrimPrefix(value, "//")
	}

	authority := rest
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		authority = rest[:end]
	}

	if at := strings.LastIndex(authority, "@"); at >= 0 {
		authority = authority[at+1:]
	}

	if bracketed, ok := strings.CutPrefix(authority, "["); ok {
		host, _, found := strings.Cut(bracketed, "]")
		if !found {
			return ""
		}

		return host
	}

	host, _, _ := strings.Cut(authority, ":")

	return host
}

func isScheme(candidate string) bool {
	if candidate == "" || !isASCIILetter(candidate[0]) {
		return false
	}

	for i := 0; i < len(candidate); i++ {
		c := candidate[i]
		if !isASCIILetter(c) && !isASCIIDigit(c) && c != '+' && c != '-' && c != '.' {
			return false
		}
	}

	return true
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isASCIIDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func isASCIIAlphanumeric(c byte) bool {
	return isASCIILetter(c) || isASCIIDigit(c)
}

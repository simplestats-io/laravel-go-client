package rules

import "net/url"

// TrackingCodeAliases maps each tracking code to the query parameters read for it, in order.
type TrackingCodeAliases map[string][]string

// TrackingCodeNames lists the default codes in their documented order.
var TrackingCodeNames = []string{"source", "medium", "campaign", "term", "content"}

// DefaultTrackingCodes returns the default aliases of php-client's TrackingCodes::DEFAULTS. The
// referer is no tracking code: it comes from the Referer header, never from the query.
func DefaultTrackingCodes() TrackingCodeAliases {
	return TrackingCodeAliases{
		"source":   {"utm_source", "ref"},
		"medium":   {"utm_medium", "adGroup", "adGroupId"},
		"campaign": {"utm_campaign"},
		"term":     {"utm_term"},
		"content":  {"utm_content"},
	}
}

// ResolveTrackingCodes resolves every code of aliases from query, the first non-empty alias
// wins. Codes without a value are missing from the result. As in PHP, a repeated name keeps its
// last value, and array syntax (utm_source[]=x) never matches an alias.
func ResolveTrackingCodes(query url.Values, aliases TrackingCodeAliases) map[string]string {
	resolved := map[string]string{}

	for code, names := range aliases {
		for _, name := range names {
			if value := LastValue(query, name); !IsEmptyValue(value) {
				resolved[code] = value

				break
			}
		}
	}

	return resolved
}

// LastValue is the value PHP keeps for a repeated query name: the last one.
func LastValue(values url.Values, name string) string {
	list := values[name]
	if len(list) == 0 {
		return ""
	}

	return list[len(list)-1]
}

// IsEmptyValue is PHP's empty() for strings, which is also true for "0" and which the other
// clients rely on.
func IsEmptyValue(value string) bool {
	return value == "" || value == "0"
}

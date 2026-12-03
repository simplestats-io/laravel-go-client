package rules

import (
	"crypto/sha256"
	"encoding/hex"
)

// VisitorHash is substr(sha256(ip . userAgent . day . salt), 0, 32), with day as Y-m-d and salt
// the application key (APP_KEY, the raw "base64:..." string). The backend regenerates this hash
// when a client omits it, so every implementation must produce the same bytes: changing it
// splits visitors and is a breaking change.
func VisitorHash(ip, userAgent, day, salt string) string {
	sum := sha256.Sum256([]byte(ip + userAgent + day + salt))

	return hex.EncodeToString(sum[:16])
}

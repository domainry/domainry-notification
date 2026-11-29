package monitoringmodel

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// ContentReference is an opaque, stable selector. Tempo receives no raw
// Notification event or delivery identity beyond the separately authorized
// owner execution identifier.
func ContentReference(kind, identity string) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(kind) + "\x00" + strings.TrimSpace(identity)))
	return strings.TrimSpace(kind) + ":" + hex.EncodeToString(digest[:])
}

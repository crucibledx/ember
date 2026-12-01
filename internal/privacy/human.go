package privacy

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// KeyID identifies a hash key without revealing it: the first 8 hex digits of its SHA-256. Agents and gateways
// compare key ids to find a mismatched key.
func KeyID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:8]
}

func hashHumanList(key []byte, value string) string {
	ids := strings.Split(value, ",")
	for i, id := range ids {
		if id != "" && !strings.HasPrefix(id, "h1:") {
			ids[i] = hashHuman(key, id)
		}
	}
	return strings.Join(ids, ",")
}

func hashHuman(key []byte, id string) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(id))
	return "h1:" + hex.EncodeToString(mac.Sum(nil)[:8])
}

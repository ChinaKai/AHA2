package store

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

func stableStoreID(prefix string, values ...string) string {
	digest := sha256.Sum256([]byte(strings.Join(values, "\x00")))
	return prefix + "_" + fmt.Sprintf("%x", digest[:12])
}

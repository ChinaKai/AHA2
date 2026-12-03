package domain

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
)

func NewID(prefix string) string {
	var value [10]byte
	return randomID(prefix, value[:])
}

// NewTaskID generates an ID using the number in an allocated Task code.
// An invalid code falls back to a random ID that is safe as a path segment.
func NewTaskID(code string) string {
	number, ok := strings.CutPrefix(code, "task-")
	if !ok || len(number) < 3 || strings.Trim(number, "0123456789") != "" {
		return NewID("task")
	}
	var value [3]byte
	return randomID("task_"+number, value[:])
}

func randomID(prefix string, value []byte) string {
	if _, err := rand.Read(value); err != nil {
		panic(fmt.Sprintf("generate id: %v", err))
	}
	return prefix + "_" + hex.EncodeToString(value)
}

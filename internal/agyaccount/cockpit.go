package agyaccount

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxCockpitBytes      = 256 << 10
	maxCockpitAccounts   = 25
	maxRefreshTokenBytes = 8192
)

var ErrInvalidCockpit = errors.New("invalid Cockpit Tools JSON")

type cockpitEntry struct {
	email   string
	refresh string
	detail  string
}

func parseCockpit(data []byte) ([]cockpitEntry, error) {
	if len(data) > MaxCockpitBytes {
		return nil, fmt.Errorf("%w: file exceeds 256 KiB", ErrInvalidCockpit)
	}
	var raw []json.RawMessage
	if !utf8.Valid(data) || json.Unmarshal(data, &raw) != nil || len(raw) == 0 || len(raw) > maxCockpitAccounts {
		return nil, fmt.Errorf("%w: expected a JSON array of 1–25 accounts", ErrInvalidCockpit)
	}

	entries := make([]cockpitEntry, len(raw))
	counts := make(map[string]int)
	for i, record := range raw {
		entries[i] = parseCockpitEntry(record)
		if entries[i].email != "" {
			counts[entries[i].email]++
		}
	}
	for i := range entries {
		if entries[i].detail == "" && counts[entries[i].email] > 1 {
			entries[i].detail = "duplicate_email"
		}
	}
	return entries, nil
}

func parseCockpitEntry(raw json.RawMessage) (entry cockpitEntry) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, _ := decoder.Token(); token != json.Delim('{') {
		entry.detail = "expected_object"
		return
	}

	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		key, _ := decoder.Token()
		name := key.(string) // raw is a valid JSON object
		var value json.RawMessage
		_ = decoder.Decode(&value)
		if _, exists := fields[name]; exists {
			entry.detail = "duplicate_field"
		}
		fields[name] = value
	}
	var email string
	_ = json.Unmarshal(fields["email"], &email)
	entry.email = normalizeEmail(email)
	_ = json.Unmarshal(fields["refresh_token"], &entry.refresh)
	switch {
	case entry.detail != "":
	case entry.email == "":
		entry.detail = "invalid_email"
	case !validRefreshToken(entry.refresh):
		entry.detail = "invalid_refresh_token"
	default:
		for name := range fields {
			switch name {
			case "email", "refresh_token", "project_id", "tags", "notes":
			default:
				entry.detail = "unknown_field"
			}
		}
	}
	return
}

func validRefreshToken(value string) bool {
	return value != "" && len(value) <= maxRefreshTokenBytes &&
		strings.IndexFunc(value, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r)
		}) == -1
}

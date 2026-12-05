package agyaccount

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
	"unicode"
)

const MaxTokenBytes = 128 << 10

var ErrInvalidToken = errors.New("invalid agy token JSON")
var errTokenIdentity = fmt.Errorf("%w: id_token_email must be an email address", ErrInvalidToken)

type tokenIdentity struct {
	email   string
	expiry  time.Time
	refresh string
}

func parseToken(data []byte) (tokenIdentity, error) {
	var identity tokenIdentity
	if len(data) > MaxTokenBytes {
		return identity, fmt.Errorf("%w: file exceeds %d bytes", ErrInvalidToken, MaxTokenBytes)
	}
	var root, token map[string]json.RawMessage
	if json.Unmarshal(data, &root) != nil || root == nil {
		return identity, fmt.Errorf("%w: expected one JSON object", ErrInvalidToken)
	}
	if json.Unmarshal(root["token"], &token) != nil || token == nil {
		return identity, fmt.Errorf("%w: token must be an object", ErrInvalidToken)
	}
	for _, field := range []string{"access_token", "refresh_token", "token_type", "expiry"} {
		value, err := requiredString(token, field, "token."+field)
		if err != nil {
			return identity, err
		}
		switch field {
		case "refresh_token":
			identity.refresh = value
		case "expiry":
			expiry, err := time.Parse(time.RFC3339Nano, value)
			if err != nil {
				return identity, fmt.Errorf("%w: token.expiry must be an RFC 3339 timestamp", ErrInvalidToken)
			}
			identity.expiry = expiry
		}
	}
	if _, err := requiredString(root, "auth_method", "auth_method"); err != nil {
		return identity, err
	}
	email, _ := requiredString(root, "id_token_email", "id_token_email")
	identity.email = normalizeEmail(email)
	if identity.email == "" {
		return identity, errTokenIdentity
	}
	return identity, nil
}

func normalizeEmail(email string) string {
	if len(email) > 254 || strings.IndexFunc(email, unicode.IsControl) >= 0 {
		return ""
	}
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email {
		return ""
	}
	return strings.ToLower(email)
}

func requiredString(object map[string]json.RawMessage, key, path string) (string, error) {
	var value string
	if json.Unmarshal(object[key], &value) != nil || strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("%w: %s must be a non-empty string", ErrInvalidToken, path)
	}
	return value, nil
}

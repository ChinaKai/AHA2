package agyaccount

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
)

const MaxTokenBytes = 128 << 10
const tokenDirectory = "antigravity-cli"
const tokenFilename = "antigravity-oauth-token"

var ErrInvalidToken = errors.New("invalid agy token JSON")

type tokenIdentity struct {
	email   string
	refresh [sha256.Size]byte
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
			identity.refresh = sha256.Sum256([]byte(value))
		case "expiry":
			if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
				return identity, fmt.Errorf("%w: token.expiry must be an RFC 3339 timestamp", ErrInvalidToken)
			}
		}
	}
	if _, err := requiredString(root, "auth_method", "auth_method"); err != nil {
		return identity, err
	}
	email, err := requiredString(root, "id_token_email", "id_token_email")
	if err != nil {
		return identity, err
	}
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email || len(email) > 254 {
		return identity, fmt.Errorf("%w: id_token_email must be an email address", ErrInvalidToken)
	}
	identity.email = strings.ToLower(email)
	return identity, nil
}

func requiredString(object map[string]json.RawMessage, key, path string) (string, error) {
	var value string
	if json.Unmarshal(object[key], &value) != nil || strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("%w: %s must be a non-empty string", ErrInvalidToken, path)
	}
	return value, nil
}

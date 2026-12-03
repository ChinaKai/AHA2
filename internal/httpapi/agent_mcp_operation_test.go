package httpapi

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMCPIntegerSchemaBounds(t *testing.T) {
	schema, err := json.Marshal(mcpInteger(-9007199254740991, 9007199254740991))
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"maximum":9007199254740991,"minimum":-9007199254740991,"type":"integer"}`
	if string(schema) != want {
		t.Fatalf("schema = %s, want %s", schema, want)
	}
}

func TestValidateMCPOperationIntegerBounds(t *testing.T) {
	revision := mcpInteger(1, 9007199254740991)
	wide := mcpInteger(9007199254740993, 9007199254740995)
	signed := mcpInteger(-9223372036854775808, 9223372036854775807)
	legacy := map[string]any{"type": "integer", "minimum": 1, "maximum": 2}
	tests := []struct {
		name   string
		schema map[string]any
		input  string
		valid  bool
	}{
		{"revision minimum", revision, "1", true},
		{"revision above int32", revision, "2147483648", true},
		{"revision maximum", revision, "9007199254740991", true},
		{"revision below minimum", revision, "0", false},
		{"revision above maximum", revision, "9007199254740992", false},
		{"wide minimum", wide, "9007199254740993", true},
		{"wide maximum", wide, "9007199254740995", true},
		{"wide below minimum", wide, "9007199254740992", false},
		{"wide above maximum", wide, "9007199254740996", false},
		{"int64 minimum", signed, "-9223372036854775808", true},
		{"int64 maximum", signed, "9223372036854775807", true},
		{"negative overflow", signed, "-9223372036854775809", false},
		{"positive overflow", signed, "9223372036854775808", false},
		{"fraction", revision, "1.5", false},
		{"exponent", revision, "1e3", false},
		{"string", revision, `"9007199254740991"`, false},
		{"null", revision, "null", false},
		{"native int minimum", legacy, "0", false},
		{"native int maximum", legacy, "3", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			decoder := json.NewDecoder(strings.NewReader(tt.input))
			decoder.UseNumber()
			var value any
			if err := decoder.Decode(&value); err != nil {
				t.Fatal(err)
			}
			if err := validateMCPOperation(value, tt.schema); (err == nil) != tt.valid {
				t.Fatalf("validateMCPOperation(%s) = %v, want valid = %t", tt.input, err, tt.valid)
			}
		})
	}
}

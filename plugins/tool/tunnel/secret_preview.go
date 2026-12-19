package main

import (
	"strings"
	"unicode/utf8"
)

// previewEdge is how many characters of a stored credential stay visible at
// each end of its dashboard preview.
const previewEdge = 3

// maskCredential returns an admin preview of a stored credential: the first
// and last three characters, so two values can be compared without showing
// the secret. Short values and unresolved ciphertext are never shown.
func maskCredential(raw string) string {
	v := strings.TrimSpace(raw)
	switch {
	case v == "":
		return "Not set"
	case isEncryptedValue(v):
		return "Not readable (still encrypted)"
	case utf8.RuneCountInString(v) < 4*previewEdge:
		return "Stored (too short to preview)"
	}
	r := []rune(v)
	return string(r[:previewEdge]) + "..." + string(r[len(r)-previewEdge:])
}

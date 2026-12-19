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
	case strings.HasPrefix(v, "wick_cenc_"):
		return "Not readable (wick_cenc_ value: server key cannot decrypt it)"
	case strings.HasPrefix(v, "wick_enc_"):
		return "Not readable (wick_enc_ value: per-user token, tools cannot decrypt it)"
	case utf8.RuneCountInString(v) < 4*previewEdge:
		return "Stored (too short to preview)"
	}
	r := []rune(v)
	return string(r[:previewEdge]) + "..." + string(r[len(r)-previewEdge:])
}

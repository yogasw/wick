package skins

import (
	"encoding/base64"
	"errors"
	"path"
	"strings"
)

// DecodeFiles turns the wire form of a skin (relative path → content, binary
// assets prefixed with "base64:") into the path → bytes map Validate and
// Install take. Paths must be plain and relative.
func DecodeFiles(in map[string]string) (map[string][]byte, error) {
	if len(in) == 0 {
		return nil, errors.New("files is empty: send at least manifest.json and tokens.css")
	}
	out := make(map[string][]byte, len(in))
	for name, v := range in {
		clean := path.Clean(strings.TrimPrefix(name, "./"))
		if clean != name || strings.HasPrefix(name, "/") || strings.Contains(name, "..") {
			return nil, errors.New(name + ": use a plain relative path")
		}
		if b64, ok := strings.CutPrefix(v, "base64:"); ok {
			b, err := base64.StdEncoding.DecodeString(b64)
			if err != nil {
				return nil, errors.New(name + ": invalid base64")
			}
			out[name] = b
			continue
		}
		out[name] = []byte(v)
	}
	return out, nil
}

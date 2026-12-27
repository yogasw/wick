package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxStructuredFields = 32
	maxStructuredBytes  = 64 << 10
)

var fieldName = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]{0,63}$")
var plainEnvValue = regexp.MustCompile("^[A-Za-z0-9_./:@%+,-]*$")

// structuredField describes a blank browser field, never a supplied value.
type structuredField struct {
	Name        string `json:"name"`
	Label       string `json:"label,omitempty"`
	Type        string `json:"type"`
	Required    bool   `json:"required"`
	Placeholder string `json:"placeholder,omitempty"`
	Help        string `json:"help,omitempty"`
}

// structuredTemplate is stored inside the existing encrypted key envelope.
// Actual submitted values are never part of this metadata.
type structuredTemplate struct {
	Mode   string            `json:"mode"`
	Format string            `json:"format"`
	Fields []structuredField `json:"fields"`
}

func parseStructured(dir, mode, format, templateText, fieldsJSON string) (*structuredTemplate, error) {
	if mode == "" || mode == "standard" {
		if format != "" || templateText != "" || fieldsJSON != "" {
			return nil, errors.New("set mode to template or form for structured fields")
		}
		return nil, nil
	}
	if dir != "to_shell" || (mode != "template" && mode != "form") {
		return nil, errors.New("template and form modes require direction to_shell")
	}
	if format == "" {
		format = "json"
		if mode == "template" {
			format = "env"
		}
	}
	if format != "env" && format != "txt" && format != "json" {
		return nil, errors.New("output_format must be env, txt or json")
	}
	spec := &structuredTemplate{Mode: mode, Format: format}
	switch mode {
	case "template":
		if fieldsJSON != "" || len(templateText) > 4096 {
			return nil, errors.New("template mode requires only a bounded empty NAME= template")
		}
		for _, line := range strings.Split(templateText, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			name, value, ok := strings.Cut(line, "=")
			if !ok || strings.TrimSpace(value) != "" {
				return nil, errors.New("template must contain empty NAME= lines only; enter values in the browser")
			}
			spec.Fields = append(spec.Fields, structuredField{
				Name: strings.TrimSpace(name), Type: "secret", Required: true,
			})
		}
	case "form":
		if templateText != "" || len(fieldsJSON) > 16<<10 || !utf8.ValidString(fieldsJSON) {
			return nil, errors.New("form mode requires only a bounded fields_json array")
		}
		dec := json.NewDecoder(strings.NewReader(fieldsJSON))
		dec.DisallowUnknownFields()
		if dec.Decode(&spec.Fields) != nil || dec.Decode(new(any)) != io.EOF {
			return nil, errors.New("fields_json must contain field metadata only (no values or defaults)")
		}
	}
	if len(spec.Fields) < 1 || len(spec.Fields) > maxStructuredFields {
		return nil, errors.New("define 1–32 fields")
	}
	seen := make(map[string]bool, len(spec.Fields))
	for i := range spec.Fields {
		f := &spec.Fields[i]
		if f.Type == "" {
			f.Type = "text"
		}
		upper := strings.ToUpper(f.Name)
		if !fieldName.MatchString(f.Name) || seen[upper] ||
			(f.Type != "text" && f.Type != "secret" && f.Type != "textarea") ||
			!validFieldHint(f.Label, 100) || !validFieldHint(f.Placeholder, 160) || !validFieldHint(f.Help, 240) {
			return nil, errors.New("invalid or duplicate field name, type or metadata")
		}
		seen[upper] = true
	}
	return spec, nil
}

func validFieldHint(s string, limit int) bool {
	return len(s) <= limit && utf8.ValidString(s) &&
		strings.IndexFunc(s, func(r rune) bool {
			return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
		}) < 0
}

// structuredPayload validates an exact JSON object from the authenticated
// browser, then serializes the selected output format server-side. The
// browser cannot bypass required fields, inject names or choose a filename.
func structuredPayload(spec *structuredTemplate, raw []byte) ([]byte, string, error) {
	invalid := errors.New("invalid structured payload")
	if len(raw) > maxStructuredBytes || !utf8.Valid(raw) {
		return nil, "", invalid
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return nil, "", invalid
	}
	fields := make(map[string]structuredField, len(spec.Fields))
	for _, f := range spec.Fields {
		fields[f.Name] = f
	}
	values := make(map[string]string, len(spec.Fields))
	for dec.More() {
		name, err := dec.Token()
		key, ok := name.(string)
		f, known := fields[key]
		if _, duplicate := values[key]; err != nil || !ok || !known || duplicate {
			return nil, "", invalid
		}
		var value *string
		if dec.Decode(&value) != nil || value == nil ||
			(f.Required && strings.TrimSpace(*value) == "") ||
			strings.ContainsRune(*value, 0) ||
			(f.Type != "textarea" && strings.ContainsAny(*value, "\r\n")) {
			return nil, "", invalid
		}
		values[key] = *value
	}
	if token, err = dec.Token(); err != nil || token != json.Delim('}') ||
		dec.Decode(new(any)) != io.EOF || len(values) != len(spec.Fields) {
		return nil, "", invalid
	}
	var output []byte
	if spec.Format == "json" {
		output, err = json.MarshalIndent(values, "", "  ")
		if err != nil {
			return nil, "", invalid
		}
		output = append(output, '\n')
	} else {
		var b strings.Builder
		for _, f := range spec.Fields {
			value := values[f.Name]
			b.WriteString(f.Name)
			b.WriteByte('=')
			if plainEnvValue.MatchString(value) {
				b.WriteString(value)
			} else {
				// JSON-style quoting retains spaces, quotes and newlines.
				// This is a data file, not a shell script.
				var encoded bytes.Buffer
				encoder := json.NewEncoder(&encoded)
				encoder.SetEscapeHTML(false)
				if err := encoder.Encode(value); err != nil {
					return nil, "", invalid
				}
				b.WriteString(strings.TrimSuffix(encoded.String(), "\n"))
			}
			b.WriteByte('\n')
		}
		output = []byte(b.String())
	}
	if len(output) > maxStructuredBytes {
		clear(output)
		return nil, "", invalid
	}
	return output, "response." + spec.Format, nil
}

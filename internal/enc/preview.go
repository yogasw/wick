package enc

import "strings"

// CredentialPreview describes a stored credential without revealing its value
// or implying that the provider has verified it.
type CredentialPreview struct {
	Status string `json:"status"`
	Mask   string `json:"mask,omitempty"`
}

// PreviewCredential masks a plaintext credential for an authorized operator.
// An unresolved Wick encryption token must never be displayed in part.
func PreviewCredential(value string) CredentialPreview {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return CredentialPreview{Status: "Not configured"}
	}
	if IsToken(trimmed) || IsMasterToken(trimmed) {
		return CredentialPreview{Status: "Unavailable"}
	}
	chars := []rune(value)
	if len(chars) < 9 {
		return CredentialPreview{Status: "Stored", Mask: "••••••"}
	}
	return CredentialPreview{Status: "Stored", Mask: string(chars[:3]) + "..." + string(chars[len(chars)-3:])}
}

// Text returns the preview as read-only display text.
func (p CredentialPreview) Text() string {
	if p.Mask == "" {
		return p.Status
	}
	return p.Status + " · " + p.Mask
}

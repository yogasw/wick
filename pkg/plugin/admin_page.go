package plugin

// HeaderAdminPageView is injected by a host that can render a service's
// declarative admin view. A response bearing AdminPageContentType is data,
// not executable HTML. Older hosts may continue to receive legacy pages.
const (
	HeaderAdminPageView     = "X-Wick-Admin-Page-View"
	HeaderAdminPageProgress = "X-Wick-Admin-Page-Progress"
	AdminPageContentType    = "application/vnd.wick.admin-page+json"
)

type AdminPageView struct {
	Description string             `json:"description,omitempty"`
	Notice      string             `json:"notice,omitempty"`
	Sections    []AdminPageSection `json:"sections"`
}
type AdminPageSection struct {
	Title       string             `json:"title"`
	Status      string             `json:"status,omitempty"`
	Description string             `json:"description,omitempty"`
	Details     []AdminPageDetail  `json:"details,omitempty"`
	Progress    *AdminPageProgress `json:"progress,omitempty"`
	Form        *AdminPageForm     `json:"form,omitempty"`
	Note        string             `json:"note,omitempty"`
}

// Optional host-owned numeric progress card, negotiated separately so older
// services and hosts retain the existing declarative view.
type AdminPageProgress struct {
	Label   string `json:"label"`
	Value   int64  `json:"value"`
	Total   int64  `json:"total"`
	Known   bool   `json:"known"`
	Active  bool   `json:"active"`
	Summary string `json:"summary,omitempty"`
	Rate    string `json:"rate,omitempty"`
	ETA     string `json:"eta,omitempty"`
	Updated string `json:"updated,omitempty"`
}

type AdminPageDetail struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Code  bool   `json:"code,omitempty"`
}
type AdminPageForm struct {
	// Action is a service-relative admin route (not a browser URL).
	Action string           `json:"action"`
	Submit string           `json:"submit"`
	Help   string           `json:"help,omitempty"`
	Fields []AdminPageField `json:"fields,omitempty"`
}
type AdminPageField struct {
	Name        string `json:"name"`
	Label       string `json:"label"`
	Type        string `json:"type"`
	Placeholder string `json:"placeholder,omitempty"`
	Value       string `json:"value,omitempty"` // checkbox value only; no secret prefill
	Pattern     string `json:"pattern,omitempty"`
	Normalize   string `json:"normalize,omitempty"` // supported: workspace-slug (typed text only)
	MinLength   int    `json:"min_length,omitempty"`
	MaxLength   int    `json:"max_length,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

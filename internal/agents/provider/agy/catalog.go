package agy

import "github.com/yogasw/wick/internal/agents/provider"

// init registers agy's env + args picker catalog. Sourced from the
// Antigravity CLI docs ("Authenticate", "Headless mode", "CLI commands").
func init() {
	provider.RegisterCatalog(provider.TypeAgy, provider.ProviderCatalog{
		Env: []provider.CatalogEntry{
			{Key: "GEMINI_API_KEY", Kind: provider.CatalogString, Placeholder: "AIza...",
				Description: "Gemini API key (needs \"modelProvider\": \"gemini\" in agy settings.json; stored masked)."},
			{Key: "GOOGLE_GEMINI_BASE_URL", Kind: provider.CatalogString, Placeholder: "https://...",
				Description: "Custom Gemini API endpoint."},
			{Key: "AGY_ADC_AUTH", Kind: provider.CatalogBool, Options: []string{"true", "false"},
				Description: "Authenticate with Application Default Credentials (gcloud auth application-default login)."},
			{Key: "GOOGLE_APPLICATION_CREDENTIALS", Kind: provider.CatalogString, Placeholder: "/path/to/creds.json",
				Description: "Service-account JSON used by ADC."},
			{Key: "GOOGLE_CLOUD_QUOTA_PROJECT", Kind: provider.CatalogString, Placeholder: "my-gcp-project",
				Description: "GCP quota project for ADC auth."},
			{Key: "GOOGLE_CLOUD_LOCATION", Kind: provider.CatalogString, Placeholder: "global",
				Description: "GCP location for ADC auth."},
		},
		Args: []provider.CatalogEntry{
			{Key: "--model", Kind: provider.CatalogString, Placeholder: "gemini-3.8-flash-high",
				Description: "Model slug for every spawn (see `agy models`)."},
			{Key: "--effort", Kind: provider.CatalogEnum, Options: []string{"low", "medium", "high", "xhigh", "max"},
				Description: "Reasoning effort (supported values depend on the model)."},
			{Key: "--agent", Kind: provider.CatalogString, Placeholder: "name",
				Description: "Agent to run (see `agy agents`)."},
			{Key: "--mode", Kind: provider.CatalogEnum, Options: []string{"auto", "accept-edits", "plan"},
				Description: "Agent mode."},
			{Key: "--dangerously-skip-permissions", Kind: provider.CatalogBool, Options: []string{"true", "false"},
				Description: "Auto-approve every tool permission request."},
			{Key: "--sandbox", Kind: provider.CatalogBool, Options: []string{"true", "false"},
				Description: "Restrict the terminal tool to a sandbox."},
			{Key: "--add-dir", Kind: provider.CatalogString, Placeholder: "/abs/path",
				Description: "Extra workspace directory."},
			{Key: "--print-timeout", Kind: provider.CatalogString, Placeholder: "0s",
				Description: "Time limit per turn (0 = no limit)."},
		},
	})
}

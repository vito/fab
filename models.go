package fab

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"charm.land/catwalk/v3/pkg/catwalk"
	"charm.land/catwalk/v3/pkg/embedded"
)

// The model catalogue: the models a workstream's agents may be given,
// from catwalk's embedded catalogue (as Dagger's own model metadata is),
// for the hosted providers Dagger's LLM routes to. A workstream records
// its choice as Dagger's llm(model:, provider:) takes it; the factory
// spawns every agent of the workstream with it.

// CatalogModel is one model of the catalogue.
type CatalogModel struct {
	// Model and Provider are what a workstream records, as Dagger's
	// llm(model:, provider:) takes them. Provider is "" when Dagger infers
	// it from the model's name (claude-…, gpt-…, gemini-…), which keeps
	// Dagger's own choices, e.g. a Codex subscription for a GPT model.
	Model    string `json:"model"`
	Provider string `json:"provider,omitempty"`
	// Group is the provider it is listed under, as Dagger names it
	// ("anthropic", "openrouter", …); GroupName its display name.
	Group     string `json:"group"`
	GroupName string `json:"groupName"`
	Name      string `json:"name"`
	// ContextWindow is in tokens; prices are USD per million tokens.
	ContextWindow int64   `json:"contextWindow,omitempty"`
	InputPrice    float64 `json:"inputPrice,omitempty"`
	OutputPrice   float64 `json:"outputPrice,omitempty"`
	// Recommended is the catalogue's default large model of its provider.
	Recommended bool `json:"recommended,omitempty"`
	// Explicit overrides only. An empty list leaves only the engine default.
	Efforts []string `json:"efforts"`
}

// catalogProviders maps the catwalk providers fab lists to the provider
// names Dagger's llm(provider:) takes, in the order the catalogue lists
// them.
var catalogProviders = []struct {
	catwalk catwalk.InferenceProvider
	dagger  string
}{
	{catwalk.InferenceProviderAnthropic, "anthropic"},
	{catwalk.InferenceProviderOpenAI, "openai"},
	{catwalk.InferenceProviderOpenAI, "openai-codex"},
	{catwalk.InferenceProviderGemini, "google"},
	{catwalk.InferenceProviderOpenRouter, "openrouter"},
	{catwalk.InferenceProviderCopilot, "github-copilot"},
}

// daggerProviders are the providers Dagger's llm(provider:) knows.
var daggerProviders = []string{"anthropic", "github-copilot", "google", "local", "openai", "openai-codex", "openrouter", "other"}

// Models is the catalogue, by provider, then as catwalk lists each
// provider's models (newest first).
var Models = sync.OnceValue(func() []CatalogModel {
	byID := map[catwalk.InferenceProvider]catwalk.Provider{}
	for _, p := range embedded.GetAll() {
		byID[p.ID] = p
	}
	out := []CatalogModel{}
	for _, cp := range catalogProviders {
		p, ok := byID[cp.catwalk]
		if !ok {
			continue
		}
		codex := cp.dagger == "openai-codex"
		if codex {
			p.Name = "OpenAI Codex"
		}
		for _, m := range p.Models {
			if m.ID == "" {
				continue
			}
			// Dagger's llmconfig excludes Codex-only IDs from API-key
			// OpenAI. Ordinary GPT names still use engine inference.
			if cp.catwalk == catwalk.InferenceProviderOpenAI && strings.Contains(m.ID, "codex") != codex {
				continue
			}
			out = append(out, CatalogModel{
				Model:         m.ID,
				Provider:      routeProvider(cp.dagger, m.ID),
				Group:         cp.dagger,
				GroupName:     p.Name,
				Name:          m.Name,
				ContextWindow: m.ContextWindow,
				InputPrice:    m.Pricing.Input,
				OutputPrice:   m.Pricing.Output,
				Recommended:   m.ID == p.DefaultLargeModelID,
				Efforts:       modelEfforts(cp.dagger, m),
			})
		}
	}
	return out
})

func modelEfforts(provider string, m catwalk.Model) []string {
	// Catwalk's OpenAI levels don't describe the subscription endpoint.
	// Use openai/codex rust-v0.120.0 codex-rs/models-manager/models.json
	// for its known models, plus "none" to clear Dagger's effort setting.
	if provider == "openai-codex" {
		switch m.ID {
		case "gpt-5.3-codex", "gpt-5.2-codex", "gpt-5.1-codex-max":
			return []string{"none", "low", "medium", "high", "xhigh"}
		case "gpt-5.1-codex", "gpt-5-codex":
			return []string{"none", "low", "medium", "high"}
		case "gpt-5.1-codex-mini", "gpt-5-codex-mini":
			return []string{"none", "medium", "high"}
		}
	}
	if !m.CanReason() {
		return []string{}
	}
	levels := m.ReasoningEffortLevels()
	if len(levels) == 0 {
		// Dagger translates these levels to thinking-token budgets for
		// reasoning models without native effort controls.
		levels = []string{"low", "medium", "high"}
	}
	if m.Reasoning.Thinking == catwalk.ThinkingToggleable && !slices.Contains(levels, "none") {
		levels = append([]string{"none"}, levels...)
	}
	return levels
}

type modelChoice struct {
	Model    string `json:"model"`
	Provider string `json:"provider,omitempty"`
	Effort   string `json:"effort,omitempty"`
}

func (c *modelChoice) validate() error {
	c.Model = strings.TrimSpace(c.Model)
	c.Provider = strings.TrimSpace(c.Provider)
	c.Effort = strings.TrimSpace(c.Effort)
	if err := CheckModel(c.Model, c.Provider); err != nil || c.Effort == "" {
		return err
	}
	// The engine default and models outside the catalogue have no known
	// restrictions. Match the route, not just the model ID, for listed ones.
	levels := []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
	for _, m := range Models() {
		// Dagger accepts Codex-only IDs with or without the routing
		// prefix, even when the caller omits the provider.
		id := c.Model
		if m.Group == "openai-codex" && (c.Provider == "" || c.Provider == m.Group) {
			id = strings.TrimPrefix(id, "openai-codex/")
		} else if m.Provider != c.Provider && m.Group != c.Provider {
			continue
		}
		if m.Model == id {
			levels = m.Efforts
			break
		}
	}
	if !slices.Contains(levels, c.Effort) {
		return fmt.Errorf("unsupported reasoning effort %q for this model", c.Effort)
	}
	return nil
}

// Leave ordinary native model names to Dagger's inference, including
// its choice of API key or subscription for shared GPT names. Pin the
// dedicated Codex route and third-party providers explicitly.
func routeProvider(provider, model string) string {
	switch {
	case provider == "anthropic" && strings.HasPrefix(model, "claude-"),
		provider == "google" && strings.HasPrefix(model, "gemini-"),
		provider == "openai" && strings.HasPrefix(model, "gpt-") && !strings.Contains(model, "codex"):
		return ""
	}
	return provider
}

// CheckModel validates a workstream's model choice: a provider only with
// a model, and one Dagger knows. Any model name goes: a recording, a
// local model, or one newer than the catalogue.
func CheckModel(model, provider string) error {
	switch {
	case provider == "":
		return nil
	case model == "":
		return fmt.Errorf("provider %q needs a model", provider)
	case !slices.Contains(daggerProviders, provider):
		return fmt.Errorf("unknown provider %q (Dagger knows %s)", provider, strings.Join(daggerProviders, ", "))
	}
	return nil
}

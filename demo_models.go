package fab

import (
	"sync"

	"charm.land/catwalk/v3/pkg/catwalk"
)

// UseDemoModels replaces catwalk's catalogue with a fixed one, for the demo
// and tests. Catwalk releases add, rename and drop models, so nothing that
// names a model may depend on which they list.
func UseDemoModels() {
	Models = sync.OnceValue(func() []CatalogModel { return catalogue(demoProviders()) })
}

// demoProviders has what the demo and the tests pick from. A model without
// efforts doesn't reason.
func demoProviders() []catwalk.Provider {
	model := func(id, name string, efforts ...string) catwalk.Model {
		m := catwalk.Model{ID: id, Name: name, ContextWindow: 200_000,
			Reasoning: catwalk.Reasoning{Thinking: catwalk.ThinkingNever}}
		if len(efforts) > 0 {
			m.Reasoning = catwalk.Reasoning{Thinking: catwalk.ThinkingToggleable, EffortLevels: catwalk.NewEffortLevels(efforts...)}
		}
		return m
	}
	provider := func(id catwalk.InferenceProvider, name string, models ...catwalk.Model) catwalk.Provider {
		return catwalk.Provider{ID: id, Name: name, DefaultLargeModelID: models[0].ID, Models: models}
	}
	levels := []string{"low", "medium", "high"}
	return []catwalk.Provider{
		provider(catwalk.InferenceProviderAnthropic, "Anthropic",
			model("claude-opus-4-6", "Claude Opus 4.6", "low", "medium", "high", "max"),
			model("claude-sonnet-5", "Claude Sonnet 5", levels...)),
		provider(catwalk.InferenceProviderOpenAI, "OpenAI",
			model("gpt-5", "GPT-5", levels...),
			model("gpt-5.3-codex", "GPT-5.3 Codex", levels...),
			model("gpt-4.1", "GPT-4.1")),
		provider(catwalk.InferenceProviderGemini, "Google Gemini",
			model("gemini-2.5-flash", "Gemini 2.5 Flash", levels...)),
		provider(catwalk.InferenceProviderOpenRouter, "OpenRouter",
			model("anthropic/claude-opus-4.6", "Claude Opus 4.6", levels...),
			model("openai/gpt-5.3-codex", "GPT-5.3 Codex", levels...)),
		provider(catwalk.InferenceProviderCopilot, "GitHub Copilot",
			model("claude-sonnet-5", "Claude Sonnet 5"),
			model("gpt-5.3-codex", "GPT-5.3 Codex")),
	}
}

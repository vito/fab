package fab

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestModels(t *testing.T) {
	models := Models()
	groups := map[string]int{}
	for _, m := range models {
		groups[m.Group]++
		if m.Model == "" || m.Name == "" || m.GroupName == "" {
			t.Errorf("incomplete entry %+v", m)
		}
		// What the workstream records must route where it is listed:
		// by Dagger's inference from the name, or explicitly.
		inferred := strings.HasPrefix(m.Model, "claude-") && m.Group == "anthropic" ||
			strings.HasPrefix(m.Model, "gemini-") && m.Group == "google" ||
			strings.HasPrefix(m.Model, "gpt-") && !strings.Contains(m.Model, "codex") && m.Group == "openai"
		if inferred && m.Provider != "" || !inferred && m.Provider != m.Group {
			t.Errorf("%s/%s records provider %q", m.Group, m.Model, m.Provider)
		}
		if m.Group == "openai" && strings.Contains(m.Model, "codex") {
			t.Errorf("Codex model offered with API key: %+v", m)
		}
		if m.Group == "openai-codex" && (!strings.Contains(m.Model, "codex") || m.GroupName != "OpenAI Codex") {
			t.Errorf("unexpected subscription entry: %+v", m)
		}
	}
	for _, g := range []string{"anthropic", "openai", "openai-codex", "google", "openrouter", "github-copilot"} {
		if groups[g] == 0 {
			t.Errorf("no %s models in the catalogue: %v", g, groups)
		}
	}
	if len(groups) != 6 {
		t.Errorf("groups %v", groups)
	}
	for _, route := range []struct{ model, provider string }{
		{"gpt-5.3-codex", "openai-codex"},
		{"gpt-5.3-codex", "github-copilot"},
		{"openai/gpt-5.3-codex", "openrouter"},
		{"gpt-4.1", ""},
	} {
		if !slices.ContainsFunc(models, func(m CatalogModel) bool {
			return m.Model == route.model && m.Provider == route.provider
		}) {
			t.Errorf("missing route %+v", route)
		}
	}
	// Copilot's Claude models would route to Anthropic by name.
	i := slices.IndexFunc(models, func(m CatalogModel) bool {
		return m.Group == "github-copilot" && strings.HasPrefix(m.Model, "claude-")
	})
	if i < 0 || models[i].Provider != "github-copilot" {
		t.Errorf("copilot's claude models: %+v", models[max(i, 0)])
	}
}

func TestCodexEfforts(t *testing.T) {
	models := Models()
	for _, tc := range []struct {
		id     string
		levels []string
	}{
		{"gpt-5.3-codex", []string{"none", "low", "medium", "high", "xhigh"}},
		{"gpt-5.1-codex", []string{"none", "low", "medium", "high"}},
		{"gpt-5.1-codex-mini", []string{"none", "medium", "high"}},
	} {
		i := slices.IndexFunc(models, func(m CatalogModel) bool {
			return m.Model == tc.id && m.Provider == "openai-codex"
		})
		if i < 0 || !slices.Equal(models[i].Efforts, tc.levels) {
			t.Errorf("want %s on openai-codex with levels %v", tc.id, tc.levels)
		}
		for _, provider := range []string{"openai-codex", ""} {
			for _, level := range []string{"", "none", "minimal", "low", "medium", "high", "xhigh", "max"} {
				want := level == "" || slices.Contains(tc.levels, level)
				for _, id := range []string{tc.id, "openai-codex/" + tc.id} {
					choice := modelChoice{Model: id, Provider: provider, Effort: level}
					if err := choice.validate(); (err == nil) != want {
						t.Errorf("%+v: want valid=%t, got %v", choice, want, err)
					}
					if choice.Model != id {
						t.Errorf("validation rewrote %q to %q", id, choice.Model)
					}
				}
			}
		}
	}
	copilot := modelChoice{Model: "gpt-5.3-codex", Provider: "github-copilot", Effort: "xhigh"}
	if copilot.validate() == nil {
		t.Error("subscription efforts leaked into Copilot")
	}
}

func TestCheckModel(t *testing.T) {
	for _, ok := range [][2]string{{"", ""}, {"claude-opus-4-6", ""}, {"anthropic/claude-opus-4.6", "openrouter"}, {"recording/W10=", ""}, {"llama3", "local"}} {
		if err := CheckModel(ok[0], ok[1]); err != nil {
			t.Errorf("CheckModel(%q, %q): %v", ok[0], ok[1], err)
		}
	}
	for _, bad := range [][2]string{{"", "openrouter"}, {"gpt-5", "opneai"}} {
		if err := CheckModel(bad[0], bad[1]); err == nil {
			t.Errorf("CheckModel(%q, %q) passed", bad[0], bad[1])
		}
	}
}

func TestAPIWorkstreamModel(t *testing.T) {
	srv, _ := apiServer(t)

	var cat struct{ Models []CatalogModel }
	call(t, srv, "GET", "/v1/models", nil, 200, &cat)
	if len(cat.Models) != len(Models()) {
		t.Fatalf("GET /v1/models: %d models, want %d", len(cat.Models), len(Models()))
	}

	call(t, srv, "POST", "/v1/workstreams", map[string]string{"title": "No model", "provider": "openrouter"}, 400, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]string{"title": "Bad provider", "model": "gpt-5", "provider": "nope"}, 400, nil)

	call(t, srv, "POST", "/v1/workstreams", map[string]string{"title": "Unsupported", "model": "gpt-4.1", "effort": "high"}, 400, nil)

	var created struct{ Workstream Workstream }
	call(t, srv, "POST", "/v1/workstreams", map[string]string{"title": "Pick a model", "repo": "vito/fab",
		"model": " anthropic/claude-opus-4.6 ", "provider": "openrouter", "effort": " high "}, 201, &created)
	if created.Workstream.Model != "anthropic/claude-opus-4.6" || created.Workstream.Provider != "openrouter" {
		t.Fatalf("created %+v", created.Workstream)
	}
	var d wsDetail
	call(t, srv, "GET", "/v1/workstreams/"+created.Workstream.ID, nil, 200, &d)
	var st struct {
		Workstream struct{ Model, Provider, Effort string }
	}
	if err := json.Unmarshal(d.State, &st); err != nil {
		t.Fatal(err)
	}
	if d.Workstream.Model != "anthropic/claude-opus-4.6" || st.Workstream.Model != "anthropic/claude-opus-4.6" || st.Workstream.Provider != "openrouter" ||
		d.Workstream.Effort != "high" || st.Workstream.Effort != "high" {
		t.Fatalf("workstream %+v, state %s", d.Workstream, d.State)
	}
	var list struct{ Workstreams []WorkstreamSummary }
	call(t, srv, "GET", "/v1/workstreams", nil, 200, &list)
	if len(list.Workstreams) != 1 || list.Workstreams[0].Model != "anthropic/claude-opus-4.6" {
		t.Fatalf("list %+v", list.Workstreams)
	}

	// None chosen: the engine's default, and nothing in the state.
	var plain struct{ Workstream Workstream }
	call(t, srv, "POST", "/v1/workstreams", map[string]string{"title": "Default model", "repo": "vito/fab"}, 201, &plain)
	var pd wsDetail
	call(t, srv, "GET", "/v1/workstreams/"+plain.Workstream.ID, nil, 200, &pd)
	var pst struct {
		Workstream struct{ Model, Provider, Effort string }
	}
	json.Unmarshal(pd.State, &pst)
	if pd.Workstream.Model != "" || pst.Workstream.Model != "" || pst.Workstream.Provider != "" || pst.Workstream.Effort != "" {
		t.Fatalf("default: workstream %+v, state %s", pd.Workstream, pd.State)
	}
}

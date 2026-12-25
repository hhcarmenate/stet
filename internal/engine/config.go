package engine

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"regexp"
	"slices"

	"github.com/hhcarmenate/stet/internal/contract"
)

type workflow struct {
	Version       int             `json:"version"`
	Start         string          `json:"start"`
	MaxReviews    int             `json:"max_reviews"`
	MaxResearches int             `json:"max_researches"`
	Steps         map[string]step `json:"steps"`
	Terminals     []string        `json:"terminals"`
}

type step struct {
	Role           string            `json:"role"`
	Save           string            `json:"save"`
	Next           string            `json:"next"`
	Inputs         map[string]string `json:"inputs"`
	OptionalInputs map[string]string `json:"optional_inputs"`
	BranchOn       string            `json:"branch_on"`
	Routes         map[string]string `json:"routes"`
	CountReview    bool              `json:"count_review"`
	CountResearch  bool              `json:"count_research"`
	LimitRoutes    []limitRoute      `json:"limit_routes"`
}

type limitRoute struct {
	When    []string `json:"when"`
	Counter string   `json:"counter"`
	Next    string   `json:"next"`
}

type role struct {
	PromptPath   string     `json:"prompt"`
	InputPath    string     `json:"input"`
	OutputPath   string     `json:"output"`
	Capability   Capability `json:"capability"`
	prompt       string
	input        *contract.Schema
	output       *contract.Schema
	outputSchema json.RawMessage
}

type Engine struct {
	workflow workflow
	roles    map[string]role
	styles   map[string]string // by format
	// Agent outputs recorded by any workflow version.
	recorded map[string]*contract.Schema
}

var artifactName = regexp.MustCompile(`^[a-z]+$`)

func Load(files fs.FS) (*Engine, error) {
	engine := new(Engine)
	for name, target := range map[string]any{"workflow.json": &engine.workflow, "roles.json": &engine.roles} {
		data, err := fs.ReadFile(files, name)
		if err != nil {
			return nil, err
		}
		if err := contract.Decode(data, target); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	engine.styles = map[string]string{}
	for name, kind := range formats {
		style, err := fs.ReadFile(files, kind.style)
		if err != nil {
			return nil, err
		}
		engine.styles[name] = string(style)
	}
	for name, spec := range engine.roles {
		expected := NoTools
		if name == "researcher" || name == "scout" {
			expected = WebRead
		}
		if name == "checker" {
			expected = WebRead
		}
		if spec.Capability != expected {
			return nil, fmt.Errorf("invalid capability for role %s", name)
		}
		prompt, err := fs.ReadFile(files, spec.PromptPath)
		if err != nil {
			return nil, err
		}
		spec.prompt = string(prompt)
		spec.input, _, err = contract.Load(files, spec.InputPath)
		if err != nil {
			return nil, fmt.Errorf("%s input schema: %w", name, err)
		}
		spec.output, spec.outputSchema, err = contract.Load(files, spec.OutputPath)
		if err != nil {
			return nil, fmt.Errorf("%s output schema: %w", name, err)
		}
		engine.roles[name] = spec
	}
	engine.recorded = map[string]*contract.Schema{}
	for _, name := range []string{"review", "draft", "report"} {
		schema, _, err := contract.Load(files, "schemas/"+name+"-recorded.json")
		if err != nil {
			return nil, fmt.Errorf("recorded %s schema: %w", name, err)
		}
		engine.recorded[name] = schema
	}
	return engine, engine.validate()
}

func (e *Engine) validate() error {
	w := e.workflow
	if _, exists := w.Steps[w.Start]; !exists || w.Version < 1 || !validLimit(w.MaxReviews) || !validLimit(w.MaxResearches) {
		return fmt.Errorf("invalid workflow version, initial step or cycle limits")
	}
	for name, stage := range w.Steps {
		if slices.Contains(w.Terminals, name) {
			return fmt.Errorf("ambiguous state %s", name)
		}
		if stage.Role != "" {
			if _, ok := e.roles[stage.Role]; !ok || !artifactName.MatchString(stage.Save) {
				return fmt.Errorf("invalid role or artifact in %s", name)
			}
		}
		switch {
		case stage.BranchOn != "":
			decision := e.roles[stage.Role].output
			if decision == nil || decision.Properties[stage.BranchOn] == nil || stage.Next != "" {
				return fmt.Errorf("invalid branch in %s", name)
			}
			choices := decision.Properties[stage.BranchOn].Enum
			if len(choices) == 0 || len(stage.Routes) != len(choices) {
				return fmt.Errorf("incomplete branches in %s", name)
			}
			for _, choice := range choices {
				if !w.hasState(stage.Routes[choice]) {
					return fmt.Errorf("invalid route %s in %s", choice, name)
				}
			}
			for _, route := range stage.LimitRoutes {
				if (route.Counter != "reviews" && route.Counter != "researches") ||
					len(route.When) == 0 || !slices.Contains(w.Terminals, route.Next) {
					return fmt.Errorf("invalid limit route in %s", name)
				}
				for _, choice := range route.When {
					if !slices.Contains(choices, choice) || slices.Contains(w.Terminals, stage.Routes[choice]) {
						return fmt.Errorf("invalid limited decision %s in %s", choice, name)
					}
				}
			}
		case !w.hasState(stage.Next):
			return fmt.Errorf("invalid transition in %s", name)
		}
	}
	return nil
}

func validLimit(n int) bool { return n >= 1 && n <= 20 }

func (w workflow) hasState(name string) bool {
	_, exists := w.Steps[name]
	return name != "" && (exists || slices.Contains(w.Terminals, name))
}

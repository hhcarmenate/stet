package engine_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/hhcarmenate/stet/internal/engine"
)

func TestParseVoice(t *testing.T) {
	voice, experiences, err := engine.ParseVoice([]byte("\ufeff# Voice\r\n\r\nShort sentences.\r\n\r\n## A heading of mine\r\nMore text.\r\n\r\n# Experiences\r\n\r\n- I migrated\r\n  forty modules.\r\n* I removed a SOAP client.\r\n"))
	if err != nil || voice != "Short sentences.\n\n## A heading of mine\nMore text." ||
		!slices.Equal(experiences, []string{"I migrated forty modules.", "I removed a SOAP client."}) {
		t.Fatalf("voice %q, experiences %q, %v", voice, experiences, err)
	}
	for name, text := range map[string]string{
		"empty": "", "headings only": "# Voice\n# Experiences\n", "no section": "I write short sentences.", "loose text": "# Experiences\nI migrated forty modules.",
		"too long": "# Voice\n" + strings.Repeat("a", 33<<10), "not UTF-8": "# Voice\n\xff",
	} {
		if _, _, err := engine.ParseVoice([]byte(text)); err == nil {
			t.Errorf("accepted a voice file with %s", name)
		}
	}
}

// voiceRuntime adds an experience to the draft and records every input.
type voiceRuntime struct {
	*scripted
	experience string
	inputs     map[string]string
}

func (r *voiceRuntime) Invoke(ctx context.Context, inv engine.Invocation) (engine.Result, error) {
	r.inputs[inv.Role] = string(inv.Input)
	result, err := r.scripted.Invoke(ctx, inv)
	if err == nil && inv.Role == "writer" {
		var draft map[string]any
		if err := json.Unmarshal(result.Output, &draft); err != nil {
			return result, err
		}
		draft["post"] = "I moved forty modules to Vue 3. " + draft["post"].(string)
		draft["experience_sources"] = []map[string]string{{"excerpt": "I moved forty modules to Vue 3.", "experience": r.experience}}
		result.Output, err = json.Marshal(draft)
	}
	return result, err
}

func TestOnlyApprovedExperiencesReachThePost(t *testing.T) {
	const approved = "I migrated forty modules to Vue 3."
	request := engine.Request{Topic: "test", Language: "English", Voice: "Short sentences.", Experiences: []string{approved}}
	r := &voiceRuntime{scripted: &scripted{t: t, decisions: []string{"APPROVED"}}, experience: approved, inputs: map[string]string{}}
	result, err := loadEngine(t).Run(context.Background(), r, t.TempDir(), request)
	if err != nil || result.Status != "APPROVED" || !slices.Contains(result.Human.Experiences, "I moved forty modules to Vue 3.") {
		t.Fatalf("approved experience: %+v, %v", result, err)
	}
	if !strings.Contains(r.inputs["writer"], approved) || !strings.Contains(r.inputs["writer"], "Short sentences.") {
		t.Fatalf("the voice file did not reach the writer: %s", r.inputs["writer"])
	}
	if strings.Contains(r.inputs["researcher"], approved) || strings.Contains(r.inputs["researcher"], "Short sentences.") {
		t.Fatalf("the voice file reached a role with web access: %s", r.inputs["researcher"])
	}
	r = &voiceRuntime{scripted: &scripted{t: t}, experience: "I led a team of ten.", inputs: map[string]string{}}
	result, err = loadEngine(t).Run(context.Background(), r, t.TempDir(), request)
	if err == nil || !strings.Contains(err.Error(), "did not approve") || result.Status != "FAILED" || result.Post != "" {
		t.Fatalf("invented experience: %+v, %v", result, err)
	}
}

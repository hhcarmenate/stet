package engine

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	maxVoiceBytes  = 32 << 10
	maxExperiences = 60
)

// ParseVoice reads the author's voice file. Text under a "Voice" heading shows
// how the author writes. Each bullet under an "Experiences" heading is something
// the author did and agrees to have attributed to them.
func ParseVoice(data []byte) (voice string, experiences []string, err error) {
	if !utf8.Valid(data) || len(data) > maxVoiceBytes {
		return "", nil, fmt.Errorf("the voice file must be UTF-8 text of at most %d bytes", maxVoiceBytes)
	}
	text := strings.ReplaceAll(strings.TrimPrefix(string(data), "\ufeff"), "\r\n", "\n")
	var samples []string
	section := ""
	for number, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if title := strings.ToLower(strings.TrimSpace(strings.TrimLeft(trimmed, "#"))); strings.HasPrefix(trimmed, "#") && (title == "voice" || title == "experiences") {
			section = title
			continue
		}
		switch {
		case section == "voice":
			samples = append(samples, line)
		case trimmed == "":
		case section == "":
			return "", nil, fmt.Errorf("voice file line %d is outside the Voice and Experiences sections", number+1)
		case strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* "):
			experiences = append(experiences, strings.TrimSpace(trimmed[2:]))
		case len(experiences) > 0 && line != strings.TrimLeft(line, " \t"):
			experiences[len(experiences)-1] += " " + trimmed
		default:
			return "", nil, fmt.Errorf("voice file line %d: write each experience as a bullet", number+1)
		}
	}
	voice = strings.TrimSpace(strings.Join(samples, "\n"))
	if voice == "" && len(experiences) == 0 {
		return "", nil, fmt.Errorf("the voice file has no text under a Voice or Experiences heading")
	}
	if len(experiences) > maxExperiences || slices.Contains(experiences, "") {
		return "", nil, fmt.Errorf("the voice file must have at most %d experiences and no empty bullets", maxExperiences)
	}
	return voice, experiences, nil
}

// voiceGuide is the part of the style guide that comes from the author's file.
func voiceGuide(req Request) string {
	guide := ""
	if req.Voice != "" {
		guide += "\n\nThe samples below were written by the author. Match their rhythm, sentence length, vocabulary, directness and use of humor, in the language of the post. They show how the author writes, not what is true: never take a fact, opinion or anecdote from them. The rules above win when a sample breaks them.\n\n<voice_samples>\n" + req.Voice + "\n</voice_samples>"
	}
	if len(req.Experiences) > 0 {
		guide += "\n\nApproved experiences. The author did these things and agrees to have them attributed to them. Use one only when it makes the example more concrete, and use none when it does not fit. State it at the scope given here, without adding results, numbers, names or lessons. It takes the place of another detail, so the word limit stays the same.\n"
		for _, experience := range req.Experiences {
			guide += "\n- " + experience
		}
	}
	return guide
}

type experienceSource struct {
	Excerpt    string `json:"excerpt"`
	Experience string `json:"experience"`
}

// checkExperiences rejects a draft that credits the author with an experience
// that is not in their file.
func checkExperiences(output json.RawMessage, approved any) error {
	var draft struct {
		Post    string             `json:"post"`
		Sources []experienceSource `json:"experience_sources"`
	}
	if err := json.Unmarshal(output, &draft); err != nil {
		return err
	}
	allowed, _ := approved.([]string)
	for _, source := range draft.Sources {
		same := func(experience string) bool {
			return slices.Equal(strings.Fields(experience), strings.Fields(source.Experience))
		}
		if !slices.ContainsFunc(allowed, same) {
			return fmt.Errorf("the draft uses an experience the author did not approve: %q", source.Experience)
		}
		if !strings.Contains(draft.Post, source.Excerpt) {
			return fmt.Errorf("experience excerpt is not in the post: %q", source.Excerpt)
		}
	}
	return nil
}

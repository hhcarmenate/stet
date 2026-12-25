package engine_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/hhcarmenate/stet/internal/engine"
	"github.com/hhcarmenate/stet/internal/mock"
)

type scoutRuntime struct {
	mock.Adapter
	t     *testing.T
	input struct {
		Area     string `json:"area"`
		Count    string `json:"count"`
		Previous []struct{ Topic, Angle string }
	}
	raw map[string]json.RawMessage
}

func (r *scoutRuntime) Invoke(ctx context.Context, inv engine.Invocation) (engine.Result, error) {
	if inv.Role != "scout" || inv.Capability != engine.WebRead {
		r.t.Fatalf("unexpected session: %s with %s", inv.Role, inv.Capability)
	}
	if err := json.Unmarshal(inv.Input, &r.raw); err != nil {
		r.t.Fatal(err)
	}
	if err := json.Unmarshal(inv.Input, &r.input); err != nil {
		r.t.Fatal(err)
	}
	if previous := r.raw["previous_topics"]; previous != nil {
		if err := json.Unmarshal(previous, &r.input.Previous); err != nil {
			r.t.Fatal(err)
		}
	}
	return r.Adapter.Invoke(ctx, inv)
}

func TestSuggestAvoidsApprovedTopics(t *testing.T) {
	ctx, e, runs := context.Background(), loadEngine(t), t.TempDir()
	for topic, decision := range map[string]string{"Approved topic": "APPROVED", "Rejected topic": "REJECTED"} {
		if _, err := e.Run(ctx, &scripted{t: t, decisions: []string{decision}}, runs, engine.Request{Topic: topic, Language: "English"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(runs, "20260101T000000Z-damaged"), 0700); err != nil {
		t.Fatal(err)
	}
	r := &scoutRuntime{t: t}
	result, err := e.Suggest(ctx, r, t.TempDir(), engine.SuggestRequest{Area: " databases ", Count: 3, RunsDir: runs})
	if err != nil || result.Avoided != 1 || len(result.Ideas) == 0 {
		t.Fatalf("suggestions: %+v, %v", result, err)
	}
	if r.input.Area != "databases" || r.input.Count != "3" || len(r.input.Previous) != 1 ||
		r.input.Previous[0].Topic != "Approved topic" || r.input.Previous[0].Angle == "" {
		t.Fatalf("scout input: %+v", r.input)
	}
	assertFile(t, result.Directory, "ideas.json")
}

func TestSuggestWithoutHistoryOrArea(t *testing.T) {
	r := &scoutRuntime{t: t}
	request := engine.SuggestRequest{Count: 1, RunsDir: filepath.Join(t.TempDir(), "missing")}
	if _, err := loadEngine(t).Suggest(context.Background(), r, t.TempDir(), request); err != nil {
		t.Fatal(err)
	}
	if r.raw["area"] != nil || r.raw["previous_topics"] != nil {
		t.Fatalf("empty fields were sent: %v", r.raw)
	}
	for _, count := range []int{0, 11} {
		request.Count = count
		if _, err := loadEngine(t).Suggest(context.Background(), r, t.TempDir(), request); err == nil {
			t.Fatalf("accepted %d ideas", count)
		}
	}
}

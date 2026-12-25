package contract_test

import (
	"testing"

	"github.com/hhcarmenate/stet/definition"
	"github.com/hhcarmenate/stet/internal/contract"
)

func TestEditorialContracts(t *testing.T) {
	for _, tc := range []struct {
		name, schema, input string
		valid               bool
	}{
		{"valid topic", "research-input", `{"topic":"AI-assisted development"}`, true},
		{"blank topic", "research-input", `{"topic":" "}`, false},
		{"unexpected topic fields", "research-input", `{"topic":"Go","web":true}`, false},
		{"trailing JSON", "research-input", `{"topic":"Go"} {}`, false},
		{"empty evidence", "report-recorded", `{"findings":[],"limitations":[]}`, false},
		{"non-web URL", "report-recorded", `{"findings":[{"claim":"Claim","evidence":"Evidence","title":"Title","url":"file:///file","locator":"Section"}],"limitations":[]}`, false},
		{"credential-bearing URL", "report-recorded", `{"findings":[{"claim":"Claim","evidence":"Evidence","title":"Title","url":"https://user:password@example.org/source","locator":"Section"}],"limitations":[]}`, false},
		{"unknown decision", "review", `{"decision":"PUBLISH","opinions_to_confirm":[],"feedback":[{"criterion":"clarity","detail":"Feedback"}]}`, false},
		{"research request", "review", `{"decision":"RESEARCH_REQUIRED","opinions_to_confirm":[],"feedback":[{"severity":"BLOCKER","origin":"NEW","criterion":"freshness","detail":"Check whether the trial was replicated in 2026.","justification":"The central claim depends on it."}]}`, true},
		{"unclassified feedback", "review", `{"decision":"REVISION_REQUIRED","opinions_to_confirm":[],"feedback":[{"criterion":"clarity","detail":"Feedback"}]}`, false},
		{"unknown severity", "review", `{"decision":"REVISION_REQUIRED","opinions_to_confirm":[],"feedback":[{"severity":"MINOR","origin":"NEW","criterion":"clarity","detail":"Feedback","justification":"Reason"}]}`, false},
		{"unjustified feedback", "review", `{"decision":"REVISION_REQUIRED","opinions_to_confirm":[],"feedback":[{"severity":"BLOCKER","origin":"REVERSAL","criterion":"clarity","detail":"Feedback"}]}`, false},
		{"recorded legacy review", "review-recorded", `{"decision":"REVISION_REQUIRED","feedback":[{"criterion":"clarity","detail":"Feedback"}]}`, true},
		{"draft without revision notes", "draft", `{"post":"Post","language":"English","claim_sources":[{"claim":"Claim","urls":["https://example.org"]}]}`, false},
		{"recorded legacy draft", "draft-recorded", `{"post":"Post","language":"English","claim_sources":[{"claim":"Claim","urls":["https://example.org"]}]}`, true},
		{"invalid evidence kind", "report-recorded", `{"findings":[{"claim":"Claim","evidence":"Evidence","title":"Title","url":"https://example.org/source","locator":"Section","kind":"assumption"}],"limitations":[]}`, false},
		{"report without example or trade-off", "report", `{"angle":"Idea","freshness_check":"Checked","findings":[{"claim":"Claim","evidence":"Evidence","title":"Title","url":"https://example.org/source","locator":"Section","published_on":"undated","limitations":"None","kind":"verified_fact"}],"limitations":[]}`, false},
		{"draft without opinion list", "draft", `{"post":"Post","language":"English","claim_sources":[{"claim":"Claim","urls":["https://example.org"]}],"revision_notes":[]}`, false},
		{"legacy finding", "report-recorded", `{"findings":[{"claim":"Claim","evidence":"Evidence","title":"Title","url":"https://example.org/source","locator":"Section"}],"limitations":[]}`, true},
		{"empty decision feedback", "review", `{"decision":"REJECTED","opinions_to_confirm":[],"feedback":[]}`, false},
		{"nested contract", "write-input", `{"topic":"Go","style_guide":"Style","report":{"findings":[],"limitations":[]}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema, _, err := contract.Load(definition.Files, "schemas/"+tc.schema+".json")
			if err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate([]byte(tc.input)); (err == nil) != tc.valid {
				t.Fatalf("valid=%t, error=%v", tc.valid, err)
			}
		})
	}
}

package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/hhcarmenate/stet/internal/contract"
)

// format is a kind of text that can be written from a report.
type format struct {
	label       string
	style       string
	targetWords string
	maxWords    int
	maxRunes    int
}

// DefaultFormat is also the format of runs recorded before formats existed.
const DefaultFormat = "post"

var formats = map[string]format{
	"post":    {"LinkedIn post", "prompts/style.md", "160–210", 240, 3000},
	"article": {"technical article", "prompts/style-article.md", "700–1,000", 1300, 14000},
}

func findFormat(name any) (format, error) {
	key, _ := name.(string)
	if key == "" {
		key = DefaultFormat
	}
	found, exists := formats[key]
	if !exists {
		return format{}, fmt.Errorf("unknown format %q; use post or article", key)
	}
	return found, nil
}

func (f format) prompt(text string) string {
	return strings.NewReplacer("{{format}}", f.label, "{{target_words}}", f.targetWords, "{{max_words}}", strconv.Itoa(f.maxWords)).Replace(text)
}

func (f format) check(post string) error {
	if words := len(strings.Fields(post)); words > f.maxWords {
		return fmt.Errorf("writer draft has %d words; the maximum is %d", words, f.maxWords)
	}
	if runes := utf8.RuneCountInString(post); runes > f.maxRunes {
		return fmt.Errorf("writer draft has %d characters; the maximum is %d", runes, f.maxRunes)
	}
	return nil
}

// Source identifies the approved run whose report another run reuses.
type Source struct {
	Run          string `json:"run"`
	ReportSHA256 string `json:"report_sha256"`
}

const sourceReport = "source-report.json"

// importReport reads the report of an approved run and completes the request
// with its topic. The approval has to be intact: the draft that passed review is
// what shows that the evidence was enough.
func (e *Engine) importReport(req *Request, runtime string) (json.RawMessage, error) {
	dir, err := filepath.Abs(req.From)
	if err != nil {
		return nil, err
	}
	files := store{dir: dir}
	summary, err := files.loadSummary()
	if err != nil {
		return nil, err
	}
	draft, err := files.readDraft(summary.Artifacts["draft"])
	if err != nil {
		return nil, err
	}
	if summary.Status != "APPROVED" || !files.matchesApproval(summary, draft) {
		return nil, fmt.Errorf("only an approved run with an unchanged draft can be reused; %s is %s", filepath.Base(dir), summary.Status)
	}
	if summary.Runtime != runtime {
		return nil, fmt.Errorf("reuse the run with its recorded runtime %q", summary.Runtime)
	}
	var run struct{ Request Request }
	raw, err := files.readArtifact("run.json")
	if err == nil {
		err = json.Unmarshal(raw, &run)
	}
	if err != nil {
		return nil, err
	}
	report, err := files.readArtifact(summary.Artifacts["report"])
	if err != nil {
		return nil, err
	}
	req.Topic = run.Request.Topic
	req.Source = &Source{Run: summary.RunID, ReportSHA256: digest(report)}
	return report, e.recorded["report"].Validate(report)
}

// loadSourceReport reads the copy that a run keeps of the report it reused.
func (e *Engine) loadSourceReport(files store, source Source) (map[string]any, error) {
	data, err := files.readArtifact(sourceReport)
	if err != nil {
		return nil, err
	}
	if digest(data) != source.ReportSHA256 {
		return nil, fmt.Errorf("the reused report differs from the one recorded")
	}
	if err := e.recorded["report"].Validate(data); err != nil {
		return nil, fmt.Errorf("the reused report is invalid: %w", err)
	}
	var report map[string]any
	return report, contract.Decode(data, &report)
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// skipResearch starts a run that reuses a report with the writer.
func skipResearch(stage step, req Request) step {
	if stage.Role == "" && req.Source != nil {
		stage.Next = "WRITE"
	}
	return stage
}

func reportSources(report json.RawMessage) ([]source, error) {
	var listed struct{ Findings []source }
	if err := json.Unmarshal(report, &listed); err != nil {
		return nil, err
	}
	var sources []source
	for _, finding := range listed.Findings {
		if !slices.Contains(sources, finding) {
			sources = append(sources, finding)
		}
	}
	return sources, nil
}

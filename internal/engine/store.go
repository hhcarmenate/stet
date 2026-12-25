package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/hhcarmenate/stet/internal/contract"
)

type store struct {
	dir          string
	resumeNumber int
	summaryIndex int
}

var numberedFile = regexp.MustCompile(`^([0-9]+)-`)

func (s store) decode(name string, target any) error {
	raw, err := s.readArtifact(name)
	if err == nil {
		err = contract.Decode(raw, target)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func (s *store) loadSummary() (Summary, error) {
	var summary Summary
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return summary, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if match := numberedFile.FindStringSubmatch(name); match != nil && strings.HasSuffix(name, "-resume.json") {
			n, err := strconv.Atoi(match[1])
			if err != nil {
				return summary, err
			}
			s.resumeNumber = max(s.resumeNumber, n)
		}
	}
	name := "summary.json"
	if s.resumeNumber != 0 {
		prefix := fmt.Sprintf("%02d-summary-", s.resumeNumber)
		for _, entry := range entries {
			suffix, ok := strings.CutPrefix(entry.Name(), prefix)
			if !ok || !strings.HasSuffix(suffix, ".json") {
				continue
			}
			n, err := strconv.Atoi(strings.TrimSuffix(suffix, ".json"))
			if err != nil || n < 1 {
				return summary, fmt.Errorf("invalid continuation checkpoint %s", entry.Name())
			}
			if n > s.summaryIndex {
				s.summaryIndex, name = n, entry.Name()
			}
		}
		if s.summaryIndex == 0 {
			return summary, fmt.Errorf("continuation %d has no completed checkpoint", s.resumeNumber)
		}
	}
	err = s.decode(name, &summary)
	return summary, err
}

func (s *store) saveSummary(summary Summary) error {
	if s.resumeNumber == 0 {
		return s.json("summary.json", summary)
	}
	s.summaryIndex++
	return s.json(fmt.Sprintf("%02d-summary-%04d.json", s.resumeNumber, s.summaryIndex), summary)
}

func (s store) lockDelivery() (func(), error) {
	path := filepath.Join(s.dir, ".delivery.lock")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	if err := file.Close(); err != nil {
		os.Remove(path)
		return nil, err
	}
	return func() { os.Remove(path) }, nil
}

func (s store) json(name string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return s.write(name, append(data, '\n'))
}

func (s store) write(name string, data []byte) error {
	file, err := os.CreateTemp(s.dir, ".writing-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), filepath.Join(s.dir, name))
}

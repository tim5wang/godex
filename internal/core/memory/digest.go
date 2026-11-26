package memory

import (
	"path/filepath"

	"github.com/tim5wang/godex/internal/core/insights"
	"github.com/tim5wang/godex/internal/platform/fsutil"
)

// DigestResult contains the report and candidates captured from it.
type DigestResult struct {
	Candidates []Candidate `json:"candidates"`
	Report     string      `json:"report"`
	ReportPath string      `json:"report_path,omitempty"`
}

func (m *Manager) CaptureDigest(report *insights.Report) (DigestResult, error) {
	candidates, err := NewExtractor(m).CaptureInsightsReport(report)
	if err != nil {
		return DigestResult{}, err
	}
	return DigestResult{Candidates: candidates, Report: report.Markdown()}, nil
}

// WriteReport publishes the artifact before recording its path in the result.
func (r *DigestResult) WriteReport(dir string) error {
	path := filepath.Join(dir, "memory-digest-latest.md")
	if err := fsutil.WriteFileAtomic(path, []byte(r.Report), 0644); err != nil {
		return err
	}
	r.ReportPath = path
	return nil
}

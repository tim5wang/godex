// Package longtaskprojection defines the stable LongTask and subagent views
// consumed by terminal surfaces.
package longtaskprojection

import "time"

type LongTaskRow struct {
	WorkflowID     string
	Title          string
	Description    string
	Status         string
	Total          int
	Running        int
	Completed      int
	Failed         int
	UpdatedAt      time.Time
	Project        string
	BranchName     string
	LastStoryTitle string
}

type LongTaskStoryRow struct {
	ID         string
	Title      string
	Status     string
	Passes     bool
	CommitHash string
	Error      string
}

type LongTaskDetail struct {
	Row     LongTaskRow
	Stories []LongTaskStoryRow
}

type SubagentRow struct {
	JobID          string
	DisplayTitle   string
	Objective      string
	Status         string
	MergeStatus    string
	LastPhase      string
	LastMessage    string
	Result         string
	Error          string
	WorkerID       string
	SandboxID      string
	SourceBranchID string
	WorkerBranchID string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

type LongTaskRollbackResult struct {
	Success      bool
	StoryID      string
	CommitRevert string
	Error        string
}

type LongTaskLookupEntry struct {
	LongTaskID string
	StoryID    string
	Status     string
	Title      string
}

type LongTaskLookupResult struct {
	Entries []LongTaskLookupEntry
	Error   string
}

type LongTaskGCSweepResult struct {
	WorkflowID   string
	RemovedCount int
	RemovedBytes int64
	KeptCount    int
	DryRun       bool
	Error        string
}

package longtaskprojection

import (
	"strings"

	"github.com/tim5wang/godex/internal/agent"
)

func LongTask(v agent.LongTaskView) LongTaskRow {
	title := strings.TrimSpace(v.WorkflowID)
	if title == "" {
		title = v.LongTaskID
	}
	row := LongTaskRow{
		WorkflowID:  v.WorkflowID,
		Title:       title,
		Description: v.Description,
		Status:      v.Status,
		Total:       v.Total,
		Running:     v.Running,
		Completed:   v.Completed,
		Failed:      v.Failed,
		Project:     v.Project,
		BranchName:  v.BranchName,
	}
	if len(v.Stories) > 0 {
		row.UpdatedAt = v.Stories[len(v.Stories)-1].UpdatedAt
	}
	row.LastStoryTitle = LastStoryTitle(v)
	return row
}

func LongTaskDetailView(v agent.LongTaskView) LongTaskDetail {
	row := LongTask(v)
	stories := make([]LongTaskStoryRow, 0, len(v.Stories))
	for _, story := range v.Stories {
		stories = append(stories, LongTaskStoryRow{
			ID:         story.NodeID,
			Title:      strings.TrimSpace(story.Title),
			Status:     story.Status,
			Passes:     story.Passes,
			CommitHash: ShortCommitHash(story.CommitHash),
			Error:      strings.TrimSpace(story.Error),
		})
	}
	return LongTaskDetail{Row: row, Stories: stories}
}

func LastStoryTitle(v agent.LongTaskView) string {
	if len(v.Stories) == 0 {
		return ""
	}
	for i := len(v.Stories) - 1; i >= 0; i-- {
		story := v.Stories[i]
		if !story.Passes && story.Status != "completed" {
			return strings.TrimSpace(story.Title)
		}
	}
	return strings.TrimSpace(v.Stories[len(v.Stories)-1].Title)
}

func ShortCommitHash(hash string) string {
	hash = strings.TrimSpace(hash)
	if len(hash) <= 7 {
		return hash
	}
	return hash[:7]
}

func Subagent(v agent.DurableSubagentJobView) SubagentRow {
	return SubagentRow{
		JobID:          v.JobID,
		DisplayTitle:   v.DisplayTitle,
		Objective:      v.Objective,
		Status:         v.Status,
		MergeStatus:    v.MergeStatus,
		LastPhase:      v.LastPhase,
		LastMessage:    v.LastMessage,
		Result:         v.Result,
		Error:          v.Error,
		WorkerID:       v.WorkerID,
		SandboxID:      v.SandboxID,
		SourceBranchID: v.SourceBranchID,
		WorkerBranchID: v.WorkerBranchID,
		CreatedAt:      v.CreatedAt,
		UpdatedAt:      v.UpdatedAt,
	}
}

func Rollback(v agent.LongTaskRollbackResult) LongTaskRollbackResult {
	return LongTaskRollbackResult{
		Success:      strings.TrimSpace(v.ConflictRef) == "" && !v.Conflict,
		StoryID:      v.StoryID,
		CommitRevert: v.CommitHash,
		Error:        v.Message,
	}
}

func GCSweep(v agent.LongTaskGCSweepResult) LongTaskGCSweepResult {
	return LongTaskGCSweepResult{
		WorkflowID:   v.WorkflowID,
		RemovedCount: v.DeletedRuns + v.DeletedIndexes,
		KeptCount:    v.Retained,
		DryRun:       v.DryRun,
	}
}

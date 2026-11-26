package backend

import (
	"github.com/tim5wang/godex/internal/agent"
	"github.com/tim5wang/godex/internal/services/longtaskprojection"
)

type LongTaskRow = longtaskprojection.LongTaskRow
type LongTaskStoryRow = longtaskprojection.LongTaskStoryRow
type LongTaskDetail = longtaskprojection.LongTaskDetail
type SubagentRow = longtaskprojection.SubagentRow
type LongTaskRollbackResult = longtaskprojection.LongTaskRollbackResult
type LongTaskLookupEntry = longtaskprojection.LongTaskLookupEntry
type LongTaskLookupResult = longtaskprojection.LongTaskLookupResult
type LongTaskGCSweepResult = longtaskprojection.LongTaskGCSweepResult

func projectLongTaskView(view agent.LongTaskView) LongTaskRow {
	return longtaskprojection.LongTask(view)
}

func projectLongTaskDetail(view agent.LongTaskView) LongTaskDetail {
	return longtaskprojection.LongTaskDetailView(view)
}

func projectSubagentRow(view agent.DurableSubagentJobView) SubagentRow {
	return longtaskprojection.Subagent(view)
}

func projectRollbackResult(result agent.LongTaskRollbackResult) LongTaskRollbackResult {
	return longtaskprojection.Rollback(result)
}

func projectGCSweepResult(result agent.LongTaskGCSweepResult) LongTaskGCSweepResult {
	return longtaskprojection.GCSweep(result)
}

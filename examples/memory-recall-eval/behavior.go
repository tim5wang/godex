package main

// BehaviorCase measures whether memory improves a later task instead of only
// measuring retrieval. It is model-free and opt-in through a JSON fixture.
type BehaviorCase struct {
	ID             string `json:"id"`
	Task           string `json:"task"`
	MemorySource   string `json:"memory_source,omitempty"`
	BaselinePassed bool   `json:"baseline_passed"`
	WithMemory     bool   `json:"with_memory_passed"`
	WrongMemory    bool   `json:"wrong_memory_used"`
}

type BehaviorReport struct {
	Cases              int     `json:"cases"`
	BaselinePassRate   float64 `json:"baseline_pass_rate"`
	WithMemoryPassRate float64 `json:"with_memory_pass_rate"`
	Improvement        float64 `json:"improvement"`
	WrongMemoryRate    float64 `json:"wrong_memory_rate"`
}

func EvaluateBehavior(cases []BehaviorCase) BehaviorReport {
	report := BehaviorReport{Cases: len(cases)}
	if len(cases) == 0 {
		return report
	}
	baseline, memory, wrong := 0, 0, 0
	for _, item := range cases {
		if item.BaselinePassed {
			baseline++
		}
		if item.WithMemory {
			memory++
		}
		if item.WrongMemory {
			wrong++
		}
	}
	total := float64(len(cases))
	report.BaselinePassRate = float64(baseline) / total
	report.WithMemoryPassRate = float64(memory) / total
	report.Improvement = report.WithMemoryPassRate - report.BaselinePassRate
	report.WrongMemoryRate = float64(wrong) / total
	return report
}

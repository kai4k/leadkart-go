package adapters

// The list readers' parameter builders, for the routing test (every filter field binds) and the plan
// gates (the shipped statements planned with the values the readers bind).
var (
	ListPageParams        = listPageParams
	ReceivablesPageParams = receivablesPageParams
)

// PipelineQueueStates are the states the Home's queues read, for the test that holds them to HomeQueues' literal.
func PipelineQueueStates() []string {
	out := make([]string, 0, len(pipelineQueueStates))
	for _, s := range pipelineQueueStates {
		out = append(out, s.String())
	}
	return out
}

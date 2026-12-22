package events

// Stable sync error codes are persisted with the runtime status observation.
const (
	CodeFinalizedReorg      = "finalized_reorg"
	CodeReorgTooDeep        = "reorg_too_deep"
	CodeNoCommonAncestor    = "no_common_ancestor"
	CodeSourceInconsistent  = "source_inconsistent"
	CodeBackfillCycleFailed = "backfill_cycle_failed"
	CodeSyncCycleFailed     = "sync_cycle_failed"
)

// IsSafetyHaltCode identifies errors that fence readiness for the active chain writer term.
func IsSafetyHaltCode(code string) bool {
	switch code {
	case CodeFinalizedReorg, CodeReorgTooDeep, CodeNoCommonAncestor, CodeSourceInconsistent:
		return true
	default:
		return false
	}
}

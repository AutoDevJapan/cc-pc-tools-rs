//go:build windows

package main

// Recorded only from the existing strict collector's final native observation.
// These fields report collection; they do not issue a history or packet grant.
type askStrictJobObservation struct {
	rootPID uint32
	rootCreation uint64
	observed, signalled, total uint32
	totalKnown, collected bool
}

// Run after the supervisor's deferred handle closes. Never change Reaped here:
// a protocol response or a diagnostic cannot repair an uncollected native Job.
func (observed *askStrictJobObservation) publish(result *askChildResult, history bool) {
	result.CollectionObserved = observed.observed
	result.CollectionSignalled = observed.signalled
	result.CollectionTotal = observed.total
	result.CollectionTotalKnown = observed.totalKnown
	result.CollectionRootPID = observed.rootPID
	result.CollectionRootCreation = observed.rootCreation
	if !history {
		return
	}
	result.CollectionReason = "history_job_collection_unavailable"
	if observed.collected && result.Started && result.Assigned && result.WaitVerified && result.Reaped &&
		observed.totalKnown && observed.total > 0 && observed.observed == observed.total &&
		observed.signalled == observed.observed && observed.rootPID > 0 && observed.rootCreation > 0 {
		result.CollectionReason = "history_job_collected"
	}
}

// A validated operation still needs the same held root and the complete
// process count from main's strict Job collector.
func askStrictJobResultComplete(result askChildResult, root askNativeProcess) bool {
	return !result.TimedOut && result.Exit == 0 && askStrictJobResultCollected(result, root)
}

// Collection can be established even when the worker failed or was stopped.
func askStrictJobResultCollected(result askChildResult, root askNativeProcess) bool {
	return result.Started && result.Assigned && result.WaitVerified && result.Reaped &&
		result.CollectionTotalKnown &&
		result.CollectionTotal > 0 && result.CollectionObserved == result.CollectionTotal &&
		result.CollectionSignalled == result.CollectionObserved &&
		root.PID != 0 && root.Creation != 0 &&
		result.CollectionRootPID == root.PID && result.CollectionRootCreation == root.Creation
}

// A completed exchange alone is never sufficient. Require the native root
// generation and the full strict Job observation from this same child result.
func unslopHistoryChildComplete(result askChildResult) bool {
	capture := result.Capture
	if result.CollectionReason != "history_job_collected" || capture == nil ||
		capture.NativeProcess == nil || !askStrictJobResultComplete(result, *capture.NativeProcess) {
		return false
	}
	return capture.historyStdin.complete() && capture.Complete &&
		!capture.Overflow && capture.protocolReason == "history_protocol_complete" &&
		capture.protocolWritesComplete && !capture.protocolWriteFailed && !capture.protocolIOFailed
}

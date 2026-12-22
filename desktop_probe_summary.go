package main

// scansWithheld counts one scan of each theater as failed that a pause after a
// refusal kept from starting. Without it the summary of a refusal that goes on
// shows no failure, only that nothing ran.
func (summary *monitoringSummary) scansWithheld(theaterIDs []string) {
	if summary == nil {
		return
	}
	summary.mu.Lock()
	defer summary.mu.Unlock()
	for _, theaterID := range theaterIDs {
		current := summary.theater(theaterID)
		current.Started++
		current.Completed++
		current.Failed++
	}
}

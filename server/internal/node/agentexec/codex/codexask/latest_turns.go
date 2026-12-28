package codexask

// latestTurnsParams asks thread/turns/list for the latest turns of a thread, without their items ("notLoaded") or with
// them ("full").
type latestTurnsParams struct {
	ThreadID      string `json:"threadId"`
	SortDirection string `json:"sortDirection"`
	ItemsView     string `json:"itemsView"`
	Limit         int    `json:"limit"`
}

// LatestTurns is what thread/turns/list is asked for the last limit turns of thread, with their items when full.
func LatestTurns(thread string, limit int, full bool) any {
	view := "notLoaded"
	if full {
		view = "full"
	}
	return latestTurnsParams{ThreadID: thread, SortDirection: "desc", ItemsView: view, Limit: limit}
}

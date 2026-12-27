package prompts

// AfterRewind is e told once more because its message was rewound away: without a word of it.
func (e SuperviseEntry) AfterRewind() SuperviseEntry {
	return SuperviseEntry{ID: e.ID, Title: e.Title, Kind: e.Kind, Report: e.Report, Link: e.Link, Rewound: true}
}

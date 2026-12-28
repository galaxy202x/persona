package main

import "time"

type user struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Name     string `json:"name"`
}

type mergeRequest struct {
	ID             int64  `json:"id"`
	IID            int64  `json:"iid"`
	ProjectID      int64  `json:"project_id"`
	Title          string `json:"title"`
	Description    string `json:"description"`
	State          string `json:"state"`
	SourceBranch   string `json:"source_branch"`
	TargetBranch   string `json:"target_branch"`
	WebURL         string `json:"web_url"`
	UpdatedAt      string `json:"updated_at"`
	Author         user   `json:"author"`
	Assignees      []user `json:"assignees"`
	Reviewers      []user `json:"reviewers"`
	UserNotesCount int    `json:"user_notes_count"`
	References     struct {
		Full string `json:"full"`
	} `json:"references"`
	SHA             string     `json:"sha"`
	MergeCommitSHA  string     `json:"merge_commit_sha"`
	SquashCommitSHA string     `json:"squash_commit_sha"`
	MergedAt        *time.Time `json:"merged_at"`
	Draft           *bool      `json:"draft"`
	WorkInProgress  *bool      `json:"work_in_progress"`
}

type issue struct {
	IID   int64  `json:"iid"`
	Title string `json:"title"`
	State string `json:"state"`
}

type projectInfo struct {
	ID                int64  `json:"id"`
	PathWithNamespace string `json:"path_with_namespace"`
}

type note struct {
	ID         int64  `json:"id"`
	Body       string `json:"body"`
	Author     user   `json:"author"`
	System     bool   `json:"system"`
	Resolvable bool   `json:"resolvable"`
	CreatedAt  string `json:"created_at"`
}

type mrPage struct {
	Items []mergeRequest
	Next  string
}

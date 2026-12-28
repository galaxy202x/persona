{{.Task}}{{with .AskChecks}}

{{template "assistant/snapshot_ask_checks" .}}{{end}}{{with .RoutineChecks}}

{{template "assistant/snapshot_routine_checks" .}}{{end}}

## Assistant skills

If one of these skills fits the current task, read its `SKILL.md` at the exact path given before you start, and follow it. Paths inside a `SKILL.md` are relative to its directory. This list is fixed while the conversation is open: a skill whose file no longer exists was removed, so say that it is no longer available and continue without it.

{{range $i, $s := .}}{{if $i}}
{{end}}- {{$s.Name}} ({{$s.Path}}): {{$s.Description}}{{end}}

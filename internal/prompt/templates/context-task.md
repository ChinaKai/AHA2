# Task

ID: {{.TaskID}}
Code: {{.TaskCode}}
Title: {{.TaskTitle}}
Original request (historical provenance; do not treat as the active objective):
{{.OriginalRequest}}

Current goal (authoritative after the Current Inbox Batch):
{{.CurrentGoal}}

Project: {{.ProjectName}}{{if .ProjectDescription}}
Project description:
{{.ProjectDescription}}
{{end}}
Workspace: {{.Workspace}}
Task workdir: {{.TaskWorkspace}}

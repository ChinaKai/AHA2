# Task

ID：{{.TaskID}}
编号：{{.TaskCode}}
标题：{{.TaskTitle}}
原始请求（历史来源；不要把它当作当前目标）：
{{.OriginalRequest}}

当前目标（在 Current Inbox Batch 之后具有权威性）：
{{.CurrentGoal}}

项目：{{.ProjectName}}{{if .ProjectDescription}}
项目描述：
{{.ProjectDescription}}
{{end}}
工作区：{{.Workspace}}
Task 工作目录：{{.TaskWorkspace}}

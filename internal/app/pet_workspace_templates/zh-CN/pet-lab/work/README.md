# 工作项目区（work/）

这里记录 owner 交给宠物参与的正式 AHA 项目。项目专属的文档、脚本和产出都放在 `work/<project-slug>/`。

## 规则

- **按需建档。** 只为宠物实际参与的项目建目录，使用简短、小写、无空格的 slug。
- **维护项目入口。** 每个项目必须有 `PROJECT.md`，开头写真实的 AHA 项目名和 `project_id`。
- **按读者分工。** `PROJECT.md` 给负责调度的宠物看，记录其职责、Workspace 选择、Skill、已知环境问题和红线。AHA 项目知识库给 Task Agent 看，记录代码导航、架构和技术诊断。各自维护需要的内容。
- **开工时查实时状态。** Workspace 健康状态以 `aha_project` 为准，当前活跃 Task 以 `aha_pet_work_state` 为准。

## `PROJECT.md` 模板

~~~markdown
# <AHA 项目名>

- AHA Project — `<项目原名>` (`<project_id>`)
- 定位与宠物分工 — <项目做什么，宠物负责什么>

## Workspace 约定

| Workspace | ID | 传输 | 用途 / 规则 |
| --- | --- | --- | --- |
| `<name>` | `<workspace_id>` | ssh/native | <首选用途，或明确标注禁用> |

开工时用 `aha_project` 查询实时健康状态。

## 常用 Skill 与规程

- `<skill-name>` — <用途>

## 本地目录

- `<subdir>/` — <存放内容>

## 已知问题与红线

- <已知环境问题，路径与权限红线>
~~~

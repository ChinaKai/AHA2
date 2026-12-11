# Work projects (work/)

Track formal AHA projects the owner asks the pet to join. Keep project-specific documentation, scripts, and outputs in `work/<project-slug>/`.

## Rules

- **Create records as needed.** Make a directory only when the pet participates in a project. Use a short lowercase slug without spaces.
- **Maintain a project entry point.** Every project directory needs a `PROJECT.md` with the actual AHA project name and `project_id` at the top.
- **Write for the intended reader.** The pet uses `PROJECT.md` to coordinate work. Record its responsibilities, Workspace choices, Skills, known environment issues, and boundaries there. Task Agents use the AHA project knowledge base for code navigation, architecture, and technical diagnostics. Give each reader the information they need.
- **Check live state when starting work.** Use `aha_project` for Workspace health and `aha_pet_work_state` for active Tasks.

## `PROJECT.md` template

~~~markdown
# <AHA project name>

- AHA Project — `<canonical project name>` (`<project_id>`)
- Purpose and pet responsibilities — <what the project does and what the pet handles>

## Workspace conventions

| Workspace | ID | Transport | Use / rules |
| --- | --- | --- | --- |
| `<name>` | `<workspace_id>` | ssh/native | <preferred use, or mark as prohibited> |

Check live Workspace health with `aha_project` before starting work.

## Skills and procedures

- `<skill-name>` — <when to use it>

## Local directories

- `<subdir>/` — <what goes here>

## Known issues and boundaries

- <environment issues, path restrictions, and permission boundaries>
~~~

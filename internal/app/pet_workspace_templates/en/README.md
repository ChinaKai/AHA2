# Pet workspace

This workspace holds the AHA2 pet's core documents, daily worklogs, tools, and experiments.

## Directories

| Path | Purpose | How to write |
| --- | --- | --- |
| `core/` | Identity, principles, open loops, and agenda | Use `pet_update_core` |
| `worklog/` | Daily worklogs | Use `pet_write_worklog` |
| `pet-lab/` | Work projects, hobbies, procedures, shared docs and tools, experiments, and credentials | Read and write files directly |
| `.aha2-context/` | AHA-generated runtime context and task scratch space | Read context files and write only to the scratch space AHA assigned to you |

## Pet lab layout

```text
pet-lab/
  README.md                 Navigation and rules, the only file at this level
  work/
    <project-slug>/         Create as needed for project materials, scripts, and outputs
      PROJECT.md            Project purpose, Workspace rules, Skills, and boundaries
  hobbies/
    project/<name>/         Self-contained hobby projects
    notes/                  Loose ideas, sketches, and notes
  policies/                 Pet operating procedures and long-lived ledgers
  docs/                     Shared documentation and pet references
  tools/                    Reusable tools, scripts, and check examples
  experiments/              One folder per experiment, cleared when finished
  .secrets/                 Local credentials. Never commit or expose them
```

- Keep the guide and the directories above at the top level of `pet-lab/`. Use AHA-assigned scratch space for temporary files.
- Keep project-specific materials in `work/<project-slug>/`. Put shared materials under `docs/` or `tools/` by topic.
- Keep hobby code, docs, and scripts with their projects. Store local credentials in `pet-lab/.secrets/`.
- Follow each AHA project's procedures for source changes and deployments. Keep source repositories, build artifacts, and knowledge vault contents in their designated locations.

## Guides

- [Pet lab layout and rules](pet-lab/README.md)
- [Work projects](pet-lab/work/README.md)
- [Hobbies](pet-lab/hobbies/README.md)
- [Operating procedures and ledgers](pet-lab/policies/README.md)
- [Shared documentation](pet-lab/docs/README.md)
- [Shared tools](pet-lab/tools/README.md)

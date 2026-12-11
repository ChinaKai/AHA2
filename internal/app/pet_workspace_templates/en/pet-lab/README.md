# pet-lab

This is the pet's area for work projects, tools, experiments, and hobbies. Read and write scripts, prototypes, and docs here. Use pet tools to maintain `core/` and `worklog/`. Open a regular AHA Task for changes to a project's source code.

## Layout

Keep this `README.md` and the following directories at the top level.

| Directory | Purpose | Rules |
| --- | --- | --- |
| [`work/`](work/README.md) | Formal AHA projects the owner asks the pet to join | Create `work/<project-slug>/` as needed. Each project needs a `PROJECT.md` and holds its own docs, scripts, and outputs |
| [`hobbies/`](hobbies/README.md) | Personal interests | Put self-contained projects in `hobbies/project/<name>/` and loose notes in `hobbies/notes/` |
| [`policies/`](policies/README.md) | Pet operating procedures and long-lived ledgers | Organize procedures and ledgers by topic |
| [`docs/`](docs/README.md) | Shared documentation and pet references | Organize docs by topic. File project-specific materials with the project |
| [`tools/`](tools/README.md) | Shared tools, scripts, and check examples | Organize tools by purpose. File project-specific scripts with the project |
| `experiments/` | Short technical checks and reproductions | Use one directory per experiment and clear it when finished |
| `.secrets/` | Local credentials | Keep credentials outside project directories. Never commit, print, or log them |

## Rules

- **Keep the top level for navigation and the folders above.** Keep logs with their projects. Use AHA-assigned scratch space for temporary files and keep `scratch/`, `.scratch/`, `tmp/`, and `.aha2-context/` out of the lab.
- **Reserve shared directories for cross-project materials.** Keep project-specific docs, scripts, and outputs in the corresponding `work/<project-slug>/` directory.
- **Make hobby projects self-contained.** Keep their code, docs, scripts, and logs together for archiving. Keep credentials in `.secrets/` and out of packages and commits.
- **Use the project's deployment Skill or procedure.** Maintain deployment scripts in the corresponding project.

## Tidying an existing lab

Upgrades leave existing files and folders in place. If you want to tidy an older layout, ask the pet to confirm where each item belongs and move it according to the table.

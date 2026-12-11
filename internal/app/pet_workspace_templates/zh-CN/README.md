# 宠物工作区

这里保存 AHA2 宠物的核心文档、每日工作记录、工具和实验。

## 目录

| 路径 | 用途 | 写入方式 |
| --- | --- | --- |
| `core/` | 身份、准则、未闭环事项和自主议程 | 用 `pet_update_core` |
| `worklog/` | 每日工作记录 | 用 `pet_write_worklog` |
| `pet-lab/` | 正式项目、爱好、规程、共享文档和工具、实验与凭据 | 直接读写 |
| `.aha2-context/` | AHA 生成的运行时上下文和任务 scratch | 上下文只读，仅写 AHA 分配给自己的 scratch |

## pet-lab 约定

```text
pet-lab/
  README.md                 导航与规则，根目录唯一的单文件
  work/
    <project-slug>/         按需建立，项目资料、脚本和产物都放在这里
      PROJECT.md            项目定位、Workspace 约定、Skill 和红线
  hobbies/
    project/<name>/         自包含的爱好项目
    notes/                  零散想法、图和笔记
  policies/                 宠物运维规程与长期账本
  docs/                     跨项目通用文档和宠物参考
  tools/                    跨项目可复用工具、脚本和自检样例
  experiments/              一项实验一个目录，用完即清
  .secrets/                 本地凭据，绝不提交或输出
```

- `pet-lab/` 根目录只放导航和上面的目录。临时文件走 AHA 分配的 scratch。
- 正式项目专属资料放在各自的 `work/<project-slug>/`，共享资料按主题放入 `docs/` 或 `tools/`。
- 爱好项目所需的代码、文档和脚本随项目保存。本地凭据统一留在 `pet-lab/.secrets/`。
- 业务源码修改和部署在对应 AHA 项目里按项目规程执行。源码仓库、构建产物和知识库内容留在各自的存储位置。

## 常用入口

- [pet-lab 目录和规则](pet-lab/README.md)
- [正式工作项目](pet-lab/work/README.md)
- [个人爱好](pet-lab/hobbies/README.md)
- [运维规程和账本](pet-lab/policies/README.md)
- [通用文档](pet-lab/docs/README.md)
- [共享工具](pet-lab/tools/README.md)

# ai-devops

DevOps 平台单仓库（monorepo）。由两个独立仓库合并而成，双方原有提交历史均完整保留。

## 目录结构

| 目录 | 内容 | 技术栈 | 原仓库 |
| --- | --- | --- | --- |
| `backend/` | 平台后端服务 | Go 1.21+ | devops-backend |
| `frontend/` | 平台前端控制台 | Vue 3 + Vite + TypeScript | devops-frontend |

## 快速开始

后端：

```bash
cd backend
make check     # fmt + lint + vet + test 全量校验
make build     # 编译 server / seed-admin 到 backend/bin/
```

前端：

```bash
cd frontend
npm install
npm run dev    # 本地开发
npm run build  # 类型检查 + 生产构建
```

更细的说明见 `backend/README.md` 与 `frontend/README.md`。

## 关于历史

本仓库通过 *subtree merge* 合并：`backend/` 与 `frontend/` 各自保留原仓库的全部提交，
`git log --follow <文件>` 与 `git blame` 均可回溯到合并之前的改动。

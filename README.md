# Notes

面向个人技术备忘录与轻博客的极简单二进制 Go SSR 应用：将 **PocketBase** 作为 Go 库嵌入，复用其纯 Go SQLite、认证与进程内热备能力，提供经典高对比度双栏阅读界面、独立 `/admin` 管理后台与 AI 写作 API。

## 特性
- **极轻单二进制**：Go + PocketBase（纯 Go SQLite，零 CGO）+ `goldmark` + `embed.FS`；单二进制 ~24 MB，小内存 VPS 生产常驻仅 **~11–15 MiB**，零外部 CDN / 字体外链，严格 CSP。
- **经典双栏高密度阅读**：
  - 首页高对比度标题 + 紧凑索引 + 左名右数标签列表，仅搜索时展示带 `<mark>` 高亮的上下文片段；
  - 文章页支持桌面吸顶目录（带当前章节高亮）、无目录自动 720px 居中单栏、独立语言顶栏与一键复制代码块、手机端顶部随时呼出目录；
  - 支持亮色 / 暗色 / 跟随系统三态切换（独立 `<head>` 外部脚本防首屏闪烁）。
- **公私同站、严格隔离**：未登录访客仅可见 `public` 文章，私密文章与私密专属标签完全不可见；PocketBase 原生集合 CRUD 与认证端点全部锁定，登录态与私密响应强制 `Cache-Control: private, no-store`。
- **独立 `/admin` 管理后台**：文章筛选/搜索/批量公开·私密·置顶·删除（带二次确认与分页/筛选上下文保留）、在线修改站点标题与副标题（持久化于数据库）、手动创建/下载/删除数据库一致性快照、流式导出全库 Markdown `.zip`。
- **顺手编辑器**：正文优先布局、分离「保存（留在编辑器）」与「保存并查看」（`Ctrl+S` 原地保存）、AI 并发编辑冲突保护、支持可选 NodeImage 图床中转（`+ 插图` / `Ctrl+V` 粘贴 / 拖拽，私密文章自动弹窗警示）。
- **中文 + 代码检索**：基于 SQLite `instr()` 多词子串匹配，无需 CGO 分词即可精准命中中文 2 字词与代码路径（如 `/etc/systemd`）。
- **AI 一等公民接口**：常时间比对 Bearer Token 的 REST API（`/api/agent/posts`）与配套便携 CLI `scripts/note`。

## 快速开始

```bash
# 编译
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o notes .

# 创建唯一登录账号（推荐从 stdin 传密码）
printf '%s' 'YourStrongPassword' | ./notes create-owner owner@example.com --password-stdin

# 启动服务
NOTES_SITE_TITLE="Notes" \
NOTES_AGENT_TOKENS="$(openssl rand -hex 32)" \
GOMEMLIMIT=48MiB ./notes serve --http=127.0.0.1:8090
```

## AI / 终端 CLI（`scripts/note`）

```bash
export NOTES_URL="https://blog.example.com"
export NOTES_TOKEN="<your-agent-token>"

# 新建或按 slug 合并更新（省略的字段更新时自动保留；新建默认 private）
cat article.md | ./scripts/note put my-slug --title "标题" --vis public --tags "go,linux" --summary "一句话说明"

# 搜索 / 查看 / 切换可见性 / 删除
./scripts/note list "隧道"
./scripts/note get my-slug
./scripts/note vis my-slug private
./scripts/note rm my-slug
```

也支持在脚本同目录（跟随符号链接解析）放置 `chmod 600` 的 `note.url` 和 `note.token` 免去环境变量配置。

## Agent REST API
鉴权：`Authorization: Bearer <token>` 或 `X-Agent-Token: <token>`

| 方法 | 路径 | 说明 |
| :--- | :--- | :--- |
| `GET` | `/api/agent/posts?q=&tag=&visibility=&limit=&offset=` | 列表与中英文全文搜索 |
| `GET` | `/api/agent/posts/{slug}` | 获取单篇完整 Markdown |
| `POST` | `/api/agent/posts` | 创建文章（传 `"upsert": true` 可按 slug 更新） |
| `PUT` | `/api/agent/posts/{slug}` | 按 slug 创建或合并更新（未传字段保留原值） |
| `PATCH` | `/api/agent/posts/{slug}` | 局部更新（标题/正文/标签/可见性/置顶） |
| `DELETE` | `/api/agent/posts/{slug}` | 删除文章 |

## 备份与部署
- **在线自动备份（推荐）**：服务启动时自动启用 PocketBase 进程内定时热备（每日 `03:00` 生成 `.zip` 到 `pb_data/backups/`，滚存保留 5 份），外部 cron 可用 `scripts/backup-openlist.sh` 仅负责上传至 WebDAV；`/admin?tab=backups` 亦支持随时手动创建与下载。
- **原生 systemd（推荐小内存 VPS）**：参考 `deploy/notes.service`（`MemoryHigh=80M` / `MemoryMax=112M`、`GOMEMLIMIT=48MiB`）。先创建 `/opt/notes/pb_data` 并 `chown notes:notes`，将 `env.example` 复制为 `chmod 640 root:notes` 的 `/opt/notes/env`。
- **边缘安全建议**：在反向代理或 Cloudflare WAF 上直接拦截公网访问 `/_`、`/_/*` 以及非 `/api/agent/*` 的 `/api/*` 路径，日常管理全部通过 `/admin` 完成。
- **Docker**：参考 `Dockerfile` 与 `compose.yaml`（先复制 `env.example` 为 `./env` 并确保 `./pb_data` 允许 UID `65532` 写入）。

## License
MIT

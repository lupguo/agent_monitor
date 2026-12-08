# 本地 Langfuse（开发 / e2e 用）

`docker-compose.yml` 是 Langfuse 官方文件（<https://raw.githubusercontent.com/langfuse/langfuse/main/docker-compose.yml>）的原样拷贝，
官方文件已经通过 `${LANGFUSE_IMAGE_TAG:-4}` 把 `langfuse/langfuse`、`langfuse/langfuse-worker` 固定在 v4 大版本。
`docker-compose.override.yml` 由 `docker compose` 自动合并，做两件事：

1. 预置组织 / 项目 / 用户和固定 API Key，启动后即可直接使用：

   | 项 | 值 |
   | --- | --- |
   | 组织 | `agent-monitor` |
   | 项目 | `coding-agents` |
   | Public Key | `pk-lf-agentmonitor-dev` |
   | Secret Key | `sk-lf-agentmonitor-dev` |
   | 登录账号 | `dev@agent-monitor.local` / `agentmonitor` |

2. 宿主机只暴露 Web/API 端口 `3000` 和 MinIO S3 端口 `9190`（官方默认 `9090`），
   Postgres、Redis、ClickHouse、MinIO 控制台、worker 只在 compose 内部网络可见，
   避免和本机其他数据库或另一套 Langfuse 抢端口。`!reset` / `!override` 需要 Docker Compose ≥ 2.24。

## 启动

```bash
colima start --cpu 4 --memory 8 --disk 60
cd deploy/langfuse-dev
docker compose up -d          # 只装了独立版时用 docker-compose up -d
curl -s localhost:3000/api/public/health   # 返回 {"status":"OK",...} 即就绪
```

浏览器打开 <http://localhost:3000>，用 `dev@agent-monitor.local` / `agentmonitor` 登录。

agent-monitor 对应配置（`~/.agent-monitor/config.yaml`）：

```yaml
langfuse:
  host: http://localhost:3000
  public_key: pk-lf-agentmonitor-dev
  secret_key: sk-lf-agentmonitor-dev
  environment: dev
```

运行端到端测试：在仓库根目录执行 `make e2e`。

停止：`docker compose stop`；彻底清空数据：`docker compose down -v`（会删除卷，不可恢复）。

## v4 读接口说明

v4 默认运行在 `events_only` 模式，旧的 `/api/public/traces`、`/api/public/observations`、`/api/public/sessions`
会直接返回“not available … events_only mode”。实时读取请用 `GET /api/public/v2/observations?sessionId=…`
（e2e 测试就是用它）。写入只走 OTLP：`POST /api/public/otel/v1/traces`。

## 升级远程服务器上的 Langfuse 到 v4 的注意事项

- **先备份**：Postgres（`pg_dump`）和 ClickHouse（`BACKUP DATABASE ... TO ...` 或直接快照数据卷）都要备份，确认能恢复再升级。
- **ClickHouse 版本**：v4 需要 ClickHouse ≥ 25.12（官方 compose 当前用 `26.3.x`）；旧部署常见的 `24.x` 必须先升级。
- 同步更新 web、worker（以及 ai-gateway，如有）为同一个 v4 镜像标签，再 `docker compose up -d`，等待迁移完成后检查
  `/api/public/health`。
- 官方文件中所有标了 `# CHANGEME` 的密钥（`SALT`、`ENCRYPTION_KEY`、`NEXTAUTH_SECRET`、数据库 / Redis / MinIO 密码）在远程服务器上必须换成真实值，
  不要使用本目录的 override（它只适用于本地开发）。

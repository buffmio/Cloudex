# Cloudex

面向 **AWS / Azure / GCP** 的轻量级多云主机纳管控制台。基于 **Go 1.24 + Chi v5 + PostgreSQL 16 + React 19** 构建，前端静态资源内嵌于单一可执行文件，低内存占用、开箱即用。

## 界面预览

> 以下截图均基于多云脱敏演示数据渲染。

### 总览看板
![总览看板](docs/screenshots/dashboard.png)

### 多云主机列表
![多云主机列表](docs/screenshots/instances.png)

### 实例详情与云原生监控
![实例详情与云原生监控](docs/screenshots/instance-detail.png)

### 跨云新建主机向导与按量参考价估算
![跨云新建主机向导](docs/screenshots/create-vm.png)

## 核心特性

- **单进程全栈交付，极致内存控制**
  - 前端 React 19 应用直接内嵌于 Go 单一可执行文件中，运行时零 Node.js 依赖，非 root 用户（UID `10001`）运行。
  - 资源占用轻量：默认 Compose 配置中 `cloudex` 内存限额 `512m`（`GOMEMLIMIT=384MiB`），内置 `postgres:16-alpine` 限额 `256m`（`max_connections=30`，应用连接池上限 `15`）。
- **多云主机全生命周期与跨云创建向导**
  - 统一纳管 AWS EC2、Azure Virtual Machines 与 GCP Compute Engine，支持 4-Wave 拓扑同步、Singleflight 请求去重与 429 指数退避限流。
  - 支持开机、关机、重启、升降配、重装系统、在线改密/注入公钥、修改名称、标签管理、制作自定义镜像、删除与批量操作，内置操作锁与实时任务中心。
  - 跨云新建主机向导内置公开按量零售参考价（USD）实时估算，覆盖计算规格、系统盘、数据盘与公网 IP。
- **周边基础设施一体化管理**
  - **云盘**：创建、挂载、卸载、在线扩容与删除。
  - **安全组**：入站/出站规则可视化编辑及实例安全组绑定。
  - **网络与 IP**：VPC / 子网查看，弹性公网 IP 申请、绑定、解绑、一键更换与释放。
  - **快照与镜像**：快照创建/删除与自定义镜像管理。
- **按需云原生监控（无常驻 TSDB）**
  - 直接按需拉取三云原生监控指标（CPU、磁盘读写吞吐/IOPS、网络收发速率等），采用 512 项 90 秒 LRU 内存缓存，兼顾响应速度与低内存占用。
- **内置 Web SSH 终端与密钥保险库**
  - 基于 xterm.js + WebSocket 的浏览器内 SSH 终端，支持直连与跳板机（Bastion）代理穿透。
  - 内置密码/私钥保险库与 **TOFU（Trust On First Use）** 主机公钥 SHA-256 指纹校验。
- **安全与权限治理**
  - 云账号凭据与 SSH 密钥使用 **AES-256-GCM** 加密存储；会话 JWT 签名密钥由 `CLOUDEX_MASTER_KEY` 经 **HKDF-SHA256** 派生，搭配 `HttpOnly` Cookie 认证。
  - 三级 **RBAC**（管理员 `admin` / 运维人员 `operator` / 只读成员 `viewer`）与云账号/分组粒度授权，全量写入敏感字段自动脱敏的审计日志。

## 跨云能力矩阵

Cloudex 在运行时通过 `/api/v1/capabilities` 自动下发各云厂商能力边界，前端与后端保持一致校验：

| 能力项 | AWS | Azure | GCP | 说明 |
| --- | :---: | :---: | :---: | --- |
| 资源同步 / 拓扑发现 | ✅ | ✅ | ✅ | 支持自定义启用区域与活跃区域探测 |
| 创建 / 启停 / 重启 / 删除主机 | ✅ | ✅ | ✅ | 支持单台与批量操作 |
| 升降配 / 重装系统 / 制作镜像 | ✅ | ✅ | ✅ | 内置同资源域异步任务互斥保护 |
| 在线改密 / 注入公钥（Deploy） | ❌ | ✅ | ✅ | AWS EC2 运行期不支持云接口在线改密，请使用重装系统或 Web SSH |
| 修改云端实例名称 | ✅ | ❌ | ❌ | Azure / GCP 虚拟机创建后不支持云端改名 |
| 标签管理 / 云盘 / 安全组 / 公网 IP / 快照 | ✅ | ✅ | ✅ | 统一界面管理周边计算、存储与网络资源 |
| 云原生监控指标 | ✅ | ✅ | ✅ | 统一归一化为每秒速率与百分比口径 |
| 内置 Web SSH（含跳板机 & TOFU） | ✅ | ✅ | ✅ | 统一替代原生 VNC 控制台 |

## 快速开始

### 前置要求

- Docker 24+ 与 Docker Compose v2
- 支持 `linux/amd64` 与 `linux/arm64` 架构

### 1. 克隆仓库并准备环境变量

```bash
git clone https://github.com/buffmio/Cloudex.git
cd Cloudex
cp .env.example .env
```

生成 32 字节（64 位十六进制）主密钥并写入 `.env`：

```bash
openssl rand -hex 32
```

编辑 `.env`（至少填写 `CLOUDEX_MASTER_KEY`）：

```env
CLOUDEX_MASTER_KEY=<64位十六进制或44位Base64的32字节密钥>
DATABASE_URL=postgres://cloudex:cloudex@postgres:5432/cloudex?sslmode=disable
COMPOSE_PROFILES=local-db
PORT=8080
```

> **提示**：留空 `CLOUDEX_INIT_ADMIN_PASSWORD` 时，首次打开控制台会引导你通过 Web 初始化页面创建首个管理员账号；若填写初始用户名和密码，服务将在数据库为空时自动幂等初始化管理员。

### 2. 启动内置 PostgreSQL + Cloudex

推荐直接拉取 GitHub Container Registry 预构建的多架构镜像（支持 `linux/amd64` 与 `linux/arm64`，无需本地编译）：

```bash
docker compose up -d
```

如需从本地源码自行构建镜像，可执行：

```bash
docker compose up -d --build
```

验证服务健康状态：

```bash
curl -fsS http://127.0.0.1:8080/healthz
# {"status":"ok"}
```

浏览器访问 `http://<your-host>:8080` 即可进入 Cloudex 控制台。

### 3. 外接已有 PostgreSQL 16（可选）

如果已有外部 PostgreSQL 16 实例，清空 `COMPOSE_PROFILES` 并更新 `DATABASE_URL`，即可跳过内置数据库容器：

```env
CLOUDEX_MASTER_KEY=<32字节密钥>
COMPOSE_PROFILES=
DATABASE_URL=postgres://<user>:<password>@<pg-host>:5432/<db>?sslmode=require
```

启动服务（首次启动会自动初始化表结构，无需手动导入 SQL）：

```bash
docker compose up -d
# 或本地源码构建：docker compose up -d --build
```

## 云账号接入说明

管理员登录后进入 **云账号** 页面即可添加并测试连接，同时支持按账号配置独立 HTTP/HTTPS/SOCKS 代理与同步区域范围：

- **AWS**：填写 IAM `Access Key ID` 与 `Secret Access Key`（支持国际区 `international` 与中国区 `china`）。
- **Azure**：填写 Service Principal 的 `Tenant ID`、`Client ID`、`Client Secret` 与 `Subscription ID`（支持公共云 `AzurePublicCloud` 与中国区 `AzureChinaCloud`，提供订阅自动发现与活跃区域探测）。
- **GCP**：粘贴 Service Account JSON 凭据文件（含 `project_id`、`client_email`、`private_key`）。

## 环境变量说明

| 变量名 | 必填 | 默认值 | 说明 |
| --- | :---: | --- | --- |
| `CLOUDEX_MASTER_KEY` | 是 | - | 32 字节主密钥（64 位 Hex 或 44 位标准 Base64），用于凭据加密与 JWT 密钥派生 |
| `DATABASE_URL` | 是 | - | PostgreSQL 16 连接串 |
| `PORT` | 否 | `8080` | 容器内 HTTP 服务监听端口 |
| `CLOUDEX_PORT` | 否 | `8080` | `docker-compose.yml` 映射到宿主机的端口 |
| `CLOUDEX_IMAGE` | 否 | `ghcr.io/buffmio/cloudex:latest` | `docker-compose.yml` 拉取或标记的镜像地址 |
| `COMPOSE_PROFILES` | 否 | `local-db` | 设为 `local-db` 启用内置 PG，留空则仅启动 `cloudex` |
| `CLOUDEX_INIT_ADMIN_USER` | 否 | - | 数据库 `users` 表为空时创建的初始管理员用户名 |
| `CLOUDEX_INIT_ADMIN_PASSWORD` | 否 | - | 初始管理员密码（与用户名同时非空时生效） |
| `CLOUDEX_SYNC_GLOBAL_CONCURRENCY` | 否 | `3` | 全局并发同步任务上限 |
| `CLOUDEX_SYNC_PER_ACCOUNT_CONCURRENCY` | 否 | `2` | 单个云账号的并发同步上限 |
| `CLOUDEX_SSH_MAX_SESSIONS` | 否 | `20` | 并发 Web SSH 会话总数上限 |
| `CLOUDEX_SSH_IDLE_TIMEOUT` | 否 | `30m` | Web SSH 空闲自动断开超时时间 |
| `GOMEMLIMIT` | 否 | `384MiB`（Compose） | Go 运行时软内存上限 |

## 生产部署与安全建议

1. **妥善保管 `CLOUDEX_MASTER_KEY`**：所有云账号凭据与 SSH 保险库密钥均依赖该主密钥加密存储，丢失后无法解密已有凭据，请务必安全备份。
2. **前置 HTTPS 反向代理**：生产环境建议通过 Nginx / Caddy / Traefik 提供 TLS 终止，并确保为 Web SSH 路由（`/api/v1/vms/*/ssh/ws`）启用 WebSocket Upgrade 转发与合理的长连接超时。
3. **最小权限云凭据**：建议为接入 Cloudex 的云账号按需授予计算、存储、网络与监控权限，避免直接使用根账号密钥。

## 技术栈与目录结构

- **后端**：Go 1.24 · Chi v5 · `pgx/v5` · `coder/websocket` · `yunion.io/x/cloudmux`（仅编译 AWS/Azure/GCP 驱动）
- **前端**：React 19 · TypeScript · Vite 6 · Tailwind CSS v4 · TanStack Query v5 · React Router v7 · Recharts · xterm.js

```text
Cloudex/
├── cmd/cloudex/          # 服务入口、生命周期管理与 SPA 嵌入装配
├── internal/
│   ├── api/              # Chi v5 REST / WebSocket 路由、处理器与存储层
│   ├── audit/            # 敏感字段脱敏与操作审计记录
│   ├── auth/             # JWT 会话认证、密码哈希与 RBAC 鉴权
│   ├── cloud/            # AWS / Azure / GCP 统一适配、能力矩阵与按量参考价抓取
│   ├── config/           # 环境变量解析与校验
│   ├── crypto/           # AES-256-GCM 加密与 HKDF-SHA256 密钥派生
│   ├── db/               # 数据库连接池与表结构初始化
│   ├── monitor/          # 按需云监控查询与 LRU 缓存
│   ├── sshproxy/         # WebSocket SSH 代理、跳板机穿透与 TOFU 指纹校验
│   └── syncer/           # 4-Wave 多云拓扑同步引擎与并发限流调度
├── migrations/           # PostgreSQL 16 初始化建表 SQL
├── web/                  # React 19 + Vite 前端工程（构建产物经 go:embed 打入二进制）
├── Dockerfile            # 多阶段构建（Node 22 -> Go 1.24 -> Alpine 3.21 非 root 运行）
├── docker-compose.yml    # Docker Compose 编排配置（支持内置/外接 PostgreSQL）
└── Makefile              # 常用构建与静态检查命令
```

## 本地开发与构建

宿主机未安装 Go 时，`Makefile` 会自动通过 `golang:1.24-alpine` 容器执行后端静态检查：

```bash
# 后端静态检查
make vet

# 前端类型检查与生产构建
npm --prefix web run typecheck
npm --prefix web run build

# 校验生产镜像与双模式 Compose 配置
docker build -t cloudex:local .
COMPOSE_PROFILES=local-db docker compose config -q
COMPOSE_PROFILES="" docker compose config -q
```

## 许可证

Copyright © 2026 buffmio。本项目基于 [Apache License 2.0](LICENSE)（`Apache-2.0`）发布，版权归属信息见 [NOTICE](NOTICE)。

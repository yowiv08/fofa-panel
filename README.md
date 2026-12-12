# FOFA 面板

基于 FOFA Web 登录态的多账号面板，支持账号池管理、搜索与大批量下载导出，对外提供兼容 [FOFA 官方 API](https://fofa.info/api) 的查询接口。

## 功能特性

- **多账号池**：支持批量导入/导出、批量登录、刷新额度，也支持直接导入网页登录后的 Token；账号剩余额度不足时自动停用。
- **搜索与下载导出**：小批量直接查询，超过阈值自动走下载或复用已有任务，结果支持导出 CSV / JSON。
- **兼容官方 API**：提供 `/api/v1/search/all` 和 `/api/v1/info/my`，可直接接入常用 FOFA 工具。
- **独立 API Token**：可按 Token 设置过期时间、累计请求次数与返回条数上限，并随时重置用量。
- **打码与运行配置**：内置 YesCaptcha 和自定义打码 API，支持调整任务并发、代理、同源限制及手动数据库迁移。

## 快速开始

### Docker 部署

```bash
git clone https://github.com/yowiv08/fofa-panel.git
cd fofa-panel

docker build -t fofa-panel:latest .
mkdir -p data

docker run -d \
  --name fofa-panel \
  --restart unless-stopped \
  -p 8789:8789 \
  -v "$(pwd)/data:/data" \
  fofa-panel:latest
```

启动后访问 `http://localhost:8789`，首次打开按页面提示创建管理员账号即可。数据库文件保存在 `./data/fofa.db`。

如需构建 ARM64 等其他架构镜像，可以使用 `buildx`：

```bash
docker buildx build --platform linux/arm64 --load -t fofa-panel:arm64 .
```

### 源码构建

需要 Go 1.26+ 和 Node.js 24（已启用 Corepack）。

**Linux / macOS**

```bash
cd web
corepack pnpm install --frozen-lockfile --ignore-scripts
corepack pnpm build
cd ..

mkdir -p bin
CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags="-s -w" -o bin/fofa-panel .
./bin/fofa-panel
```

**Windows (PowerShell)**

```powershell
./build.ps1
./bin/fofa-panel-ui.exe
```

## 配置说明

| 命令行参数 | 环境变量 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `-addr` | `FOFA_PANEL_ADDR` | `127.0.0.1:8789` | 监听地址（Docker 镜像默认 `0.0.0.0:8789`） |
| `-data` | `FOFA_PANEL_DATA` | `data` | 数据目录，存放 `fofa.db`（Docker 镜像默认 `/data`） |
| — | `FOFA_PANEL_USERNAME` | — | 首次启动自动创建管理员的用户名（可选） |
| — | `FOFA_PANEL_PASSWORD` | — | 首次启动自动创建管理员的密码（需与用户名同时设置） |

命令行参数优先于环境变量。不配置管理员环境变量时，首次打开网页直接创建；如果数据库里已有管理员，环境变量不会覆盖。

## 使用说明

### 账号导入、登录与导出

在「账号管理」点击批量导入（每行一条，单次最多 1000 条），支持以下格式：

```text
邮箱---密码
邮箱<Tab>密码
账号---密码---Access token---Refresh token
Access token---Refresh token
```

- 用邮箱密码导入后，可在页面单个或批量登录（单批最多 1000 个）。
- 已经在浏览器登录好的账号，直接按带 Token 的格式导入即可使用，无需重复登录。
- 点击「导出账号」会导出 TXT 文件，每行格式统一为 `账号---密码---Access token---Refresh token`。

### 查询规则与账号自动停用

单次查询默认 50 条。在「设置」中可以自定义**直接查询阈值**（默认 `50`）和**每页条数上限**（默认 `3000`，可以调得更大）：

- `size <= 阈值`：直接查询
- `size > 阈值`：创建下载任务（已有覆盖相同范围的下载时自动复用）

当账号剩余额度低于直接查询阈值时，面板会自动将其停用，避免查询时频繁报额度不足；额度恢复到阈值及以上后会自动重新启用，手动停用的账号不受影响。

### 验证码配置

登录 FOFA 需要通过 Turnstile 验证，在「设置」中选择以下任一种方式：

- **YesCaptcha**：填入 Key 并选择国际版或国内版节点。
- **自定义 API**：对接自己的打码接口，支持配置 URL、请求方法、请求头（JSON）、请求体、超时时间（1–120 秒）以及响应 Token 字段路径（如 `data.token`、`data[0].token`、`$.data.token`；返回纯文本时留空）。

自定义 API 的 URL、请求头和请求体中支持模板变量 `{{website_url}}`（FOFA 登录地址）、`{{website_key}}`（Turnstile sitekey）和 `{{page_action}}`（Turnstile action）。

### 常用设置

- **任务并发**：默认 `5`，设为 `0` 不限制并发，超出上限的任务自动排队。
- **同源访问限制**：默认开启。如需跨站调用面板接口，可在「设置 → 服务设置」中关闭。
- **代理与下载域名**：支持 HTTP / HTTPS / SOCKS5 代理，以及自定义额外下载域名。
- **数据库迁移**：更新版本时不会在启动阶段自动迁移旧库，需要升级表结构时前往「设置 → 数据库迁移」手动执行。

## API 接口

对外接口兼容 [FOFA 官方 API](https://fofa.info/api)。在左侧「API Token」页面创建 Token 后，作为 `key` 参数传入即可。

### `GET /api/v1/search/all` 搜索

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `key` | 必填 | 面板生成的 API Token |
| `qbase64` | 必填 | 查询语句的 Base64 编码（URL 传参注意转义） |
| `fields` | `host,ip,port` | 返回字段，逗号分隔 |
| `page` | `1` | 页码，从 1 开始 |
| `size` | `50` | 每页条数，受设置上限控制；超过阈值自动走下载 |
| `full` | `false` | `true` 查全部时间范围，`false` 查最近一年 |
| `r_type` | `json` | 返回格式，支持 `json` |

> 包含 `body` 字段时每页最多 500 条，包含 `cert` 或 `banner` 时最多 2000 条。下载类查询会同步等待结果，客户端建议预留 3 分钟以上超时。

请求示例（查询 `domain="example.com"`）：

```bash
curl --get 'http://localhost:8789/api/v1/search/all' \
  --max-time 210 \
  --header 'Accept: application/json' \
  --data-urlencode 'key=YOUR_API_TOKEN' \
  --data-urlencode 'qbase64=ZG9tYWluPSJleGFtcGxlLmNvbSI=' \
  --data-urlencode 'fields=host,ip,port,title' \
  --data-urlencode 'page=1' \
  --data-urlencode 'size=50'
```

返回示例：

```json
{
  "error": false,
  "consumed_fpoint": 0,
  "required_fpoints": 0,
  "size": 1,
  "page": 1,
  "mode": "extended",
  "query": "domain=\"example.com\"",
  "results": [
    ["https://example.com", "203.0.113.10", "443", "Example Domain"]
  ]
}
```

### `GET /api/v1/info/my` 账号池信息

```bash
curl --get 'http://localhost:8789/api/v1/info/my' \
  --header 'Accept: application/json' \
  --data-urlencode 'key=YOUR_API_TOKEN'
```

返回当前已启用且已登录账号的汇总可用额度（`remain_api_query`、`remain_api_data`），同时受当前 Token 自身限额约束。

### 错误响应与 Token 限额

Token 无效、过期、参数错误或额度不足等业务错误与官方 API 一致，返回 HTTP 200 及错误信息：

```json
{
  "error": true,
  "errmsg": "API Token 已过期"
}
```

每个 Token 都可以在「API Token」页面单独设置过期时间、累计请求次数上限和累计返回条数上限，也可以随时重置用量。

## 本地开发

首次启动后端前先构建一次前端（生成 `web/dist`），之后分别启动前后端即可：

```bash
# 后端
go run . -addr 127.0.0.1:8789 -data data

# 前端（另开终端，默认 http://localhost:5173，可通过 FOFA_PANEL_PROXY 修改代理目标）
cd web
corepack pnpm dev
```

## 致谢

前端基于 [Pure Admin Thin](https://github.com/pure-admin/pure-admin-thin) 6.2.0（[`f0ff132`](https://github.com/pure-admin/pure-admin-thin/commit/f0ff132561ab684bb78379239adf29f9a38ac7f1)）开发，原始 MIT 许可见 [web/LICENSE](web/LICENSE) 与 [pure-admin-license.txt](web/public/pure-admin-license.txt)。

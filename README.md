# FOFA 面板

使用 FOFA 账号的 Web 登录态进行搜索、下载和导出，支持多账号管理与 API 调用。

## 功能

- **账号管理**：添加账号、批量导入、导出账号、批量登录、启停账号及查询额度。
- **搜索与导出**：按设置的阈值选择直接查询或下载，单次默认 50 条，结果支持 CSV、JSON 导出。
- **查询规则**：直接查询阈值默认 50 条，每页条数上限默认 3000 条，均可在设置中自定义。
- **账号池**：自动选择可用账号，也可在面板中指定账号搜索。
- **任务管理**：查看进度、结果和失败原因，支持取消任务与刷新后恢复状态。
- **并发控制**：默认同时执行 5 个任务，可在设置中调整，`0` 表示不限，超出的任务自动排队。
- **API Token**：独立管理页面，支持有效期、请求次数、查询量限制及用量重置。
- **验证码服务**：支持 YesCaptcha 和自定义验证码 API。

## 快速开始

### Docker 部署

获取仓库代码后，在项目根目录执行：

```sh
docker build -t fofa-panel:latest .
mkdir -p data
docker run -d \
  --name fofa-panel \
  --restart unless-stopped \
  -p 8789:8789 \
  -v "$(pwd)/data:/data" \
  fofa-panel:latest
```

打开 <http://localhost:8789>，按页面提示创建管理员账号。

- 默认端口为 `8789`。使用其他宿主机端口时，例如 `8080`，将映射改为 `-p 8080:8789`。
- 数据保存在当前目录的 `data/fofa.db`，对应容器内的 `/data/fofa.db`。

可通过 Buildx 指定目标架构，例如构建 Linux arm64 镜像：

```sh
docker buildx build --platform linux/arm64 --load -t fofa-panel:arm64 .
```

### 从源码构建

构建环境：

- Go 1.26 或更新版本。
- Node.js 24 与 Corepack。
- pnpm 版本由 `web/package.json` 固定为 `10.28.2`。

Linux / macOS：

```sh
cd web
corepack pnpm install --frozen-lockfile --ignore-scripts
corepack pnpm typecheck
corepack pnpm build
cd ..

mkdir -p bin
CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags="-s -w" -o bin/fofa-panel .
./bin/fofa-panel
```

Windows PowerShell：

```powershell
./build.ps1
./bin/fofa-panel-ui.exe
```

程序默认监听 `127.0.0.1:8789`，数据保存到当前工作目录下的 `data/`。

## 配置

| 命令行参数 | 环境变量              | 默认值           | 说明                                            |
| ---------- | --------------------- | ---------------- | ----------------------------------------------- |
| `-addr`    | `FOFA_PANEL_ADDR`     | `127.0.0.1:8789` | HTTP 监听地址；Docker 镜像默认为 `0.0.0.0:8789` |
| `-data`    | `FOFA_PANEL_DATA`     | `data`           | 数据目录；Docker 镜像默认为 `/data`             |
| —          | `FOFA_PANEL_USERNAME` | 空               | 首次启动时可选的管理员用户名                    |
| —          | `FOFA_PANEL_PASSWORD` | 空               | 与用户名同时提供的管理员初始密码                |

命令行参数优先于环境变量。未设置管理员环境变量时，在页面完成初始化；已有管理员不会被环境变量覆盖。

账号、密码、登录态、设置、API Token、任务和搜索结果存储在同一个 SQLite 数据库中，密码和 Token 以明文保存。

升级版本时不会在启动阶段自动迁移已有数据库；如有待执行的表结构升级，可在“设置 → 数据库迁移”中查看说明并在无运行中任务时手动迁移。

查询规则、并发数、验证码服务、代理和下载域名在面板的“设置”页面修改。登录、额度刷新和搜索共用并发上限，每个账号同时执行一个任务。调整并发上限后立即生效；降低上限时，已经开始的任务继续完成。

“设置 → 服务设置 → 同源访问限制”默认开启。关闭并保存后允许跨站请求，自动响应 API 的 CORS 预检；管理接口仍需登录，对外 API 仍需有效 Token。设置立即生效并保存到数据库，不中断已有任务。跨站携带管理员登录 Cookie 时需使用 HTTPS 并重新登录；通过反向代理提供 HTTPS 时，代理应传递 `X-Forwarded-Proto: https`。

## 使用

1. 首次打开面板，创建管理员并登录。
2. 在“设置”中选择 YesCaptcha 或自定义验证码 API，填写所需配置。
3. 在“账号管理”添加或批量导入 FOFA 账号。使用邮箱密码导入后可执行单个或批量登录；已在网页登录的账号可直接导入令牌使用，无需重复登录。
4. 在“搜索”中输入 FOFA 查询语句，选择字段、结果数量和账号，提交查询。
5. 在搜索结果或任务页面查看结果，并导出 CSV / JSON。
6. 需要调用 API 时，在“API Token”页面生成 Token，并按需设置有效期及额度。

### 导入与导出账号

批量导入支持以下格式（每行一个，最多 1000 行）：

- `邮箱---密码` 或 `邮箱<Tab>密码`
- `账号---密码---Access token---Refresh token`
- `Access token---Refresh token`

添加或编辑账号及单账号登录弹窗也支持直接填写或粘贴令牌。带令牌导入的账号会直接保存登录态，可立即搜索或刷新额度；刷新额度或查询时会自动补全账号邮箱。

在“账号管理”点击“导出账号”，可导出已勾选的账号、所有符合筛选条件的账号或全部账号，支持跨页选择和导出停用账号。文件为 TXT，每行按 `账号---密码---Access token---Refresh token` 输出，账号使用登录邮箱，第三项为保存的 `access_token`，第四项为 `refresh_token`；未保存的令牌留空。

### 批量登录

每批最多提交 1000 个账号，支持仅登录尚未保存会话的账号。各账号独立执行，单个失败不会中断其他账号；面板显示排队、运行、成功、失败、取消和跳过的数量及明细。

刷新页面后可继续查看原批次，网络中断后可恢复原提交。服务重启会将未完成任务标记为中断，需要重新选择账号提交登录。

### 查询与下载

单次查询默认 50 条。“设置 → 后端查询规则”中的直接查询阈值默认 50 条，每页条数上限默认 3000 条。两项均支持正整数，可将上限调大到 3000 以上。保存后用于新提交的查询，已提交的任务继续使用提交时的规则。

实际可查询数量仍由 FOFA 账号权限和剩余额度决定。

账号剩余数据额度低于“直接查询阈值”时自动停用，不再参与新查询。例如阈值为 50 时停用剩余不足 50 条的账号，改为 20 后按 20 条判断。保存设置、登录、刷新额度及查询结束后都会更新账号状态；达到阈值的自动停用账号会恢复启用，手动停用的账号保持停用。

| 请求数量           | 执行方式                                       |
| ------------------ | ---------------------------------------------- |
| `size <= 查询阈值` | 直接查询                                       |
| `size > 查询阈值`  | 按请求数量创建下载，或复用覆盖所需范围的已有下载 |

下载不会预先查询总数。第一页下载 `size` 条；其他页下载前 `page × size` 条，再返回对应页。导出读取已保存的结果，不额外请求 FOFA。

## 验证码服务

### YesCaptcha

在设置中选择 YesCaptcha，填写 Key，并选择国际或国内服务区域。

### 自定义 API

选择自定义 API 后，配置返回验证码 Token 的接口：

| 配置项   | 说明                                                                           |
| -------- | ------------------------------------------------------------------------------ |
| API 地址 | HTTP / HTTPS URL                                                               |
| 请求方法 | GET、POST、PUT、PATCH、DELETE                                                  |
| 请求头   | JSON 对象，可填写接口所需的认证信息                                            |
| 请求体   | 支持 JSON；通过 `Content-Type` 指定表单等其他格式                              |
| 响应字段 | 如 `data.token`、`data[0].token`、`$.data.token`；纯文本或 JSON 字符串响应留空 |
| 超时时间 | 1–120 秒，默认 60 秒                                                           |

地址、请求头和请求体支持以下模板变量：

| 变量              | 内容              |
| ----------------- | ----------------- |
| `{{website_url}}` | FOFA 登录页面地址 |
| `{{website_key}}` | Turnstile sitekey |
| `{{page_action}}` | Turnstile action  |

例如接口返回 `{"data":{"token":"..."}}` 时，将响应字段设置为 `data.token`。

## API

对外接口沿用 [FOFA 官方 API](https://fofa.info/api) 的路径、参数和响应结构，使用面板生成的 API Token 作为 `key` 查询参数。

| 方法 | 路径                 | 用途                     |
| ---- | -------------------- | ------------------------ |
| GET  | `/api/v1/search/all` | 搜索并返回结果           |
| GET  | `/api/v1/info/my`    | 查询账号池信息及剩余额度 |

### 搜索

| 参数      | 默认值         | 说明                                            |
| --------- | -------------- | ----------------------------------------------- |
| `key`     | 必填           | 面板生成的 API Token                            |
| `qbase64` | 必填           | 查询语句的 UTF-8 Base64 编码，传入 URL 时需转义 |
| `fields`  | `host,ip,port` | 逗号分隔的结果字段，返回列顺序与此一致          |
| `page`    | `1`            | 页码，从 1 开始                                 |
| `size`    | `50`           | 每页条数，最多为设置中的上限（默认 3000）；超过直接查询阈值时使用下载 |
| `full`    | `false`        | `true` 查询全部时间范围；`false` 查询最近一年   |
| `r_type`  | `json`         | 响应格式，支持 JSON                             |

包含 `body` 时每页最多 500 条，包含 `cert` 或 `banner` 时每页最多 2000 条。面板与 API 共用查询规则；每页条数上限小于 50 时，省略 `size` 将使用该上限。

以下示例查询 `domain="example.com"`。将 `YOUR_API_TOKEN` 替换为面板中生成的 Token：

```sh
curl --get 'http://localhost:8789/api/v1/search/all' \
  --max-time 210 \
  --header 'Accept: application/json' \
  --data-urlencode 'key=YOUR_API_TOKEN' \
  --data-urlencode 'qbase64=ZG9tYWluPSJleGFtcGxlLmNvbSI=' \
  --data-urlencode 'fields=host,ip,port,title' \
  --data-urlencode 'page=1' \
  --data-urlencode 'size=50'
```

响应示例：

```json
{
  "error": false,
  "consumed_fpoint": 0,
  "required_fpoints": 0,
  "size": 1,
  "page": 1,
  "mode": "extended",
  "query": "domain=\"example.com\"",
  "results": [["https://example.com", "192.0.2.1", "443", "Example Domain"]]
}
```

直接查询时，响应中的 `size` 表示总匹配数；下载时表示实际导出条数。本页返回条数为 `results.length`，空结果为 `[]`。查询使用 FOFA Web 可用额度，两个 F 点字段均为 `0`。

接口同步等待结果，单个搜索任务最长执行 3 分钟，客户端需要预留相应超时时间。客户端断开后，已提交的后台任务继续执行。

### 账号池信息

```sh
curl --get 'http://localhost:8789/api/v1/info/my' \
  --header 'Accept: application/json' \
  --data-urlencode 'key=YOUR_API_TOKEN'
```

该接口汇总启用且已登录账号的 Web 额度，并受当前 Token 的剩余额度限制：

- `remain_api_query`：剩余查询次数。
- `remain_api_data`：剩余数据条数。
- `username`：面板管理员用户名。
- `email`：空字符串，接口表示整个账号池。

明确不限的额度为 `-1`，无法确定的值为 `null`。本次信息请求计入 Token 请求次数，返回的是扣除本次后的余额。

### 错误响应

参数、Token 或额度等业务错误返回 HTTP 200，通过 `error` 和 `errmsg` 判断：

```json
{
  "error": true,
  "errmsg": "API Token 已过期"
}
```

不存在的路径返回 404，不支持的请求方法返回 405，服务端故障返回 5xx。

### Token 有效期与额度

在“API Token”页面生成、修改、启停或删除 Token：

| 设置     | 行为                                 |
| -------- | ------------------------------------ |
| 有效期   | 留空为永久有效，也可指定到期时间     |
| 请求次数 | 累计请求上限，`0` 表示不限           |
| 查询量   | 累计返回数据条数上限，`0` 表示不限   |
| 重置用量 | 清零累计用量，保留 Key、有效期和限制 |

- 参数和额度校验通过的每次 API 请求计 1 次，包括账号池信息接口；后续执行失败仍计次。
- 无效参数、停用、过期和额度不足等准入拦截不计次。
- 查询量按成功返回的实际条数累计，复用下载也计入当前调用的返回条数。
- 查询前按 `size` 预留额度，额度不足时拒绝整次请求；结果不足时释放差额，失败或取消时释放预留量。
- 限制为累计值，不按日或月自动重置。存在未完成查询时，需要等待任务结束后重置用量。

Token 查询量与 FOFA 上游实际扣额分别统计。面板管理接口位于 `/api/admin/*`，通过管理员登录 Cookie 鉴权。

## 开发

首次运行 Go 程序前，先完成前端构建，生成 `web/dist`。

启动后端：

```sh
go run . -addr 127.0.0.1:8789 -data data
```

另开终端启动前端开发服务：

```sh
cd web
corepack pnpm dev
```

开发页面位于 <http://localhost:5173>，API 请求代理到 Go 服务。可通过 `FOFA_PANEL_PROXY` 调整开发代理目标地址。

运行检查：

```sh
go vet ./...

cd web
corepack pnpm typecheck
```

主要源码位于 `internal/`（后端）和 `web/src/`（前端）。

## 致谢与第三方许可

前端基于 [Pure Admin Thin](https://github.com/pure-admin/pure-admin-thin) 6.2.0，复用其布局、侧栏、多页签、主题和表格组件，业务页面与接口已针对 FOFA 面板调整。

引入版本为 [`f0ff132`](https://github.com/pure-admin/pure-admin-thin/commit/f0ff132561ab684bb78379239adf29f9a38ac7f1)。原始 MIT 版权与许可见 [web/LICENSE](web/LICENSE) 和 [pure-admin-license.txt](web/public/pure-admin-license.txt)。

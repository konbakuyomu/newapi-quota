# newapi-quota

给 [New API](https://github.com/QuantumNous/new-api) 加上「按分类的独立额度」：同一个账号、同一把 API Key，GPT、Gemini、DeepSeek 各有各的余额，互不影响。不改 New API 的代码，不在请求链路上转发任何东西。

| 管理页 | 成员页 |
| --- | --- |
| ![管理页](docs/admin.png) | ![成员页](docs/member.png) |

## 它做什么

- **分类**是一组 New API 渠道。管理员随时新建、修改、删除分类；渠道本身仍在 New API 的「渠道管理」里维护。
- 每个成员在每个分类里有一份**份额**和一个余额。份额之和不能超过分类的总额度（可以不设上限），成员之间不争抢。
- 发放方式每个分类自己选：一次性（可设到期时间），或每天、每周、每月。周期性的分类再选「每期重置为份额」还是「余额结转」。
- 成员在「我的额度」页只看到自己的各项余额和流水；管理员在「额度管理」页操作。两个页面都挂在 New API 自己的地址下，用 New API 的登录身份。
- 某个分类用完了，只有这个分类被拒绝，提示写明是哪个分类；别的分类照常用。

## 它怎么工作

```mermaid
flowchart LR
  C[成员的请求] --> N[New API<br/>选渠道、转发、计费，全是原生逻辑]
  N -- "① 发出前问一句：能过吗" --> G[闸门插件<br/>plugin/quota_gate.js]
  G --> S[newapi-quota 服务]
  N --> U[上游渠道]
  N -- "② 结算后写消费日志" --> L[(New API 的 logs 表)]
  L -- "③ 只读日志记账" --> S
  S -- "④ 发放、重置、调整时<br/>经 New API 管理接口改钱包" --> N
  S --- D[(quota 库表<br/>分类、份额、流水)]
```

三个部件，各管一件事：

1. **闸门插件**（New API 的「请求处理」插件，几十行）。请求发往上游之前，问服务「这个用户在这个渠道所属的分类里还有余额吗」，没有就拒绝。它不碰请求内容。
2. **服务**（本仓库，Go，一个容器）。自己的表放在 New API 的 PostgreSQL 里一个单独的 schema（`quota`）。用量**只从 New API 自己的消费日志读**，所以每一笔金额都是 New API 实际计费的金额，不存在第二套计价。
3. **钱包兜底**。成员在 New API 的钱包始终等于他各分类余额之和。发放、周期重置、管理员调整时，服务通过 New API 自己的管理接口同步钱包（不直接写 New API 的表）。这样即使闸门被关掉，成员最多也只能花掉发给他的总数。

这样设计是为了跟得上 New API 的更新：请求怎么路由、怎么转换、怎么计费，全部还是 New API 的原生逻辑，升级带来的新模型、新参数、新协议不需要这边跟着改。这边依赖的只有三样：插件钩子、`logs` 等四张表里的二十几个列、管理接口的「调整用户额度」。服务每次启动都会核对这些列是否还在，不在就拒绝启动并说明缺哪个，而不是带着错账运行。

## 保证和限制

保证：

- 金额以 New API 的消费日志为准，每条日志只记一次；服务停机期间的用量，恢复后从日志补记。
- 同时发出多个请求时，每个进行中的请求先预留一笔，超支最多大约一个请求的金额。
- 服务连不上时，受管渠道的请求被拒绝并提示「额度服务暂不可用」（可在插件实例里改成放行）。
- 服务对 New API 的库只有列出的那些列的只读权限，读不到渠道密钥和密码。

要知道的限制：

- **成员能用到的渠道都应该归入某个分类。** 分类之外的渠道不受闸门管，用量直接从钱包扣，会挤占他各分类的钱包兜底。
- 一个分类超支后，超出的部分已经从钱包扣掉，在补回之前别的分类可用的钱包会少这么多。「每期重置」的分类到下一期自动抹平，「余额结转」的分类会从下一期的份额里扣。
- 闸门只在绑定了它的渠道上生效。没有份额的人用了分类里的渠道（闸门没绑或被关掉时）不会记到任何份额，会在管理页顶部列出来。
- 服务第一次启动之前的历史用量不计。接管已有额度时，把当时的余额作为开户余额填进去。
- 周期中途加入的成员当期拿到完整份额。
- 新分类还没有用量记录时，「进行中的请求预留」取下限（默认 $0.01）；并发大的分类建议建的时候手工填一个值。
- 模型列表里仍会显示成员没有份额的分类的模型，调用时才被拒绝。
- 页面每次打开要向 New API 换一次登录凭证，New API 默认每个地址 20 分钟内只允许 20 次，短时间反复刷新整页会被限流几分钟。
- 只支持 New API 用 PostgreSQL 的部署。已在 `v1.0.0-rc.52` 上验证，见 [docs/verification.md](docs/verification.md)。

## 部署

需要：New API（带「请求处理」插件的版本）用 PostgreSQL、Docker。完整的上线、验证和回退步骤见 [docs/rollout.md](docs/rollout.md)，概要：

1. 在 New API 的库里执行 [deploy/privileges.sql](deploy/privileges.sql)，建立服务专用的数据库角色和 `quota` schema。
2. 用超级管理员在 New API 后台创建一个访问令牌（权限：个人资料·查看、用户·编辑）。
3. 按 [deploy/env.example](deploy/env.example) 写好 `.env`，用 [deploy/compose.yaml](deploy/compose.yaml) 启动服务。
4. 反向代理把 New API 地址下的 `/quota/` 转给服务的页面端口，见 [deploy/Caddyfile.example](deploy/Caddyfile.example)。
5. 在 New API 后台上传 [plugin/quota_gate.js](plugin/quota_gate.js)，建一个实例，绑到要管的渠道上。
6. 打开 `/quota/admin` 建分类、发份额。

### 配置

| 环境变量 | 说明 |
| --- | --- |
| `DATABASE_URL` | New API 的 PostgreSQL 库，用服务专用角色连接。必填 |
| `NEWAPI_URL` | 服务访问 New API 的地址，例如 `http://new-api:3000`。必填 |
| `NEWAPI_TOKEN` 或 `NEWAPI_TOKEN_FILE` | 超级管理员的访问令牌。必填 |
| `GATE_SECRET` 或 `GATE_SECRET_FILE` | 闸门插件要带的共享密钥，至少 24 个字符。必填 |
| `QUOTA_TIMEZONE` | 周期按哪个时区的日历计算，默认 `Asia/Shanghai` |
| `LISTEN` | 页面和接口的监听地址，默认 `:8080`。只给反向代理访问 |
| `GATE_LISTEN` | 闸门接口的监听地址，默认 `:8081`。只给 New API 访问，不要对外 |
| `HOLD_FLOOR` | 自动预留的下限，额度单位（500000 = $1），默认 `5000` |
| `HOLD_TTL` | 一个请求一直没有结果时预留保持多久，默认 `10m` |
| `NEWAPI_DATABASE_URL` | New API 的库和服务的表不在同一个库时才需要 |

### 安全

- 访问令牌带「用户·编辑」权限，能管理用户。只放在服务器上权限为 600 的 `.env` 里，不进仓库、不进聊天记录。New API 目前没有只允许调整额度的更小权限。
- 非超级管理员的令牌无法调整其他管理员的钱包（New API 的规则），所以令牌要用超级管理员创建。
- 闸门端口没有用户鉴权，只凭共享密钥，必须只在 Docker 网络内可达。
- 页面的访问者身份完全由 New API 判定：页面把访问者自己的登录凭证交给服务，服务再问 New API 这是谁。管理操作要求 New API 里的管理员角色。

## 升级 New API 之前

`lab/` 是一套隔离的实验环境：真实的 New API 二进制、PostgreSQL、假上游，加上一组端到端检查。升级前用新版本的 New API 跑一遍，全部通过再升级生产。用法见 [lab/README.md](lab/README.md)。

## 开发

```bash
go build ./... && go vet ./...
```

```bash
QUOTA_TEST_DATABASE_URL=postgres://user:pass@127.0.0.1/quota_test go test -p 1 ./internal/ledger/
```

账本的测试连真实的 PostgreSQL（库名必须以 `_test` 结尾，每个测试会重建其中的表），不设这个变量时跳过。

目录：

- `cmd/newapi-quota`：入口，读配置、启动。
- `internal/ledger`：账本。分类、份额、周期、读日志记账、闸门判定、钱包同步。
- `internal/newapi`：用到的那一小部分 New API 接口。
- `internal/web`：闸门接口、页面接口和两个页面。
- `plugin/quota_gate.js`：装进 New API 的闸门插件。
- `deploy/`：数据库权限、compose、环境变量和反向代理示例。
- `lab/`：实验环境和端到端检查。

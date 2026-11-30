# dsh-purge 移植到 codex2api：按 API Key 的提示词注入

## 结论

dsh-purge 的核心不是「往提示词里塞一段字」，而是三件事：

1. 一份可控的模板（`prompt-inject.md`）
2. 在宿主把 system prompt 组装完成、发出之前改写它
3. 保证重复注入不会叠加，且能一键回滚

插件能这么做，是因为它和宿主跑在同一台机器、同一个进程，可以直接 hook
`systemPrompt` 服务、改 `AGENTS.md`、打宿主代码补丁。

网关没有这些条件：一个进程服务 N 个客户端、4 种协议，没有「那个」system prompt。
所以移植保留第 1 和第 3 件事，把第 2 件换了个位置——从「组装器钩子」变成
「转发前的请求体改写」，把「按机器选模板」换成「按 API Key 选模板」。

## 落点

| 层 | 文件 | 作用 |
|---|---|---|
| 文本内核 | `internal/purgeprompt/purgeprompt.go` | 模板归一化、ChatML 信封修复、`{{}}` 转义、去重标记 |
| 协议适配 | `internal/purgeprompt/adapters.go` | Chat / Responses / Anthropic / Gemini 四个注入点 |
| 存储 | `database/purge_policy.go` | `purge_policies` 表，一行一个 Key，`api_key_id=0` 是全局默认 |
| 运行时快照 | `auth/purge_policy.go` | 发布时预渲染，请求只读内存，不碰数据库 |
| 请求接入 | `proxy/purge_policy.go` 和各协议 handler | 解析策略、改写请求体、记录旁路决策 |
| 管理接口 | `admin/purge_policy.go` | CRUD + 预览 |

## 从插件搬过来的东西

- `normalizeOverride()` → `NormalizeText()`：CRLF 折叠 + 外层 trim。同一份模板在
  Windows 和 Linux 上必须哈希一致，否则「有没有改过」判断会永远为真。
- `normalizeChatmlLayout()`：插件模板自带
  `<|im_start|>system:` 头和未闭合的 `<project_instructions>`。原样发给网关，
  那个头会被当成第二个 system 轮次，未闭合标签会把后面所有内容吞进项目备注。
  移植版修复排版但保留正文。
- `escapeDshInterpolation()`：只放行 `cwd/model/provider`，
  其它 `{{x}}` 拆成 `{ {x}}`。网关没有插值器，但导入的模板带着这些转义，
  保留它才能让字节和操作者看到的一致。
- `stripChatmlTags()`：把正文嵌进普通指令前先剥信封。
- 标记（默认 `[gw-policy]`）便于辨认网关指令，不单独用于去重。网关只在实际的系统指令位置检查
  是否已有完整渲染文本；历史里的引用或单独出现的标记不会跳过注入。请求内重试、换号不重新注入。

## 没有搬的东西

- 宿主补丁（`applyPatchesAllHosts`）、`AGENTS.md` 改写、权限预设、shim 注入：
  这些是「改本机安装」，和网关的转发职责无关，也不该出现在服务端。
- 身份清洗正则、网络范围拦截、红队演练库：同上，属于宿主侧行为。
- 加密默认模板槽：网关的模板是运维配置，走数据库和管理接口，不需要藏在二进制里。

## 四个注入点

| 协议 | 注入位置 | 理由 |
|---|---|---|
| `/v1/chat/completions` | `messages` 里首个非 system/developer 之前 | 保留客户端自己的 system，网关策略作为附加指令 |
| `/v1/responses`（含 WebSocket）和 `/v1/responses/compact` | 顶层 `instructions` 字段，追加在客户端值之后 | 使用协议原生指令字段，非流式压缩触发也走同一注入路径 |
| `/v1/messages` | 顶层 `system`，字符串续写 / 数组追加块 | 保持客户端原有形状，字符串还是字符串 |
| Gemini `generateContent` / `streamGenerateContent` | `systemInstruction.parts[]`（或 `system_instruction`） | 两个别名同时出现时，沿用原生转发的 `system_instruction` 优先级；不改写 `countTokens` |

四个点都不重写历史消息：插件能清洗整段组装结果，网关只拥有自己插入的那一格。

## 三种模式

- `off`：什么都不做。
- `shadow`：构造候选，输出 `[prompt-injection]` 决策日志，不记录模板、正文或密钥，**不改写请求体**。
- `enforce`：转发改写后的 body。转换失败时返回 400，不静默发送未审查内容。

## 优先级

`API Key 行` > `api_key_id=0 全局默认` > `不注入`。

默认不注入。只有 `enabled: true` 且模式是 `shadow` 或 `enforce` 才生效。
Key 上显式关闭（`enabled: false` 或 `mode: off`）仍覆盖全局默认。删除单 Key 策略会恢复继承；删除 API Key 则一并清理其策略。

## 管理接口

```
GET    /api/admin/purge-policies                  列表（不含模板正文）
POST   /api/admin/purge-policies/preview          预览渲染结果，不落库
GET    /api/admin/purge-policies/:api_key_id      单条（含模板正文）
PUT    /api/admin/purge-policies/:api_key_id      新增/更新，落库成功后发布该版本
DELETE /api/admin/purge-policies/:api_key_id      删除，落库成功后移除该策略
```

保存启用策略前会校验模板，成功保存后在当前网关进程立即生效，不需要重启。`target` 省略时为 `system`，不支持注入 `developer` 或 `user`。

## 把 prompt-inject.md 导进来

```bash
# 1) 取出现有模板
cat ~/.dsh/prompt-inject.md

# 2) 先预览，确认渲染结果
curl -sS -X POST http://127.0.0.1:8080/api/admin/purge-policies/preview \
  -H "X-Admin-Key: $ADMIN_SECRET" \
  -H 'Content-Type: application/json' \
  --data "$(jq -n --rawfile t ~/.dsh/prompt-inject.md \
      '{template:$t, mode:"shadow", target:"system"}')" | jq -r .instruction

# 3) 对指定的现有 API Key 先上 shadow（替换 42 为实际 Key ID）
curl -sS -X PUT http://127.0.0.1:8080/api/admin/purge-policies/42 \
  -H "X-Admin-Key: $ADMIN_SECRET" \
  -H 'Content-Type: application/json' \
  --data "$(jq -n --rawfile t ~/.dsh/prompt-inject.md \
      '{enabled:true, mode:"shadow", target:"system", template:$t}')"

# 4) 确认无误后切 enforce
curl -sS -X PUT http://127.0.0.1:8080/api/admin/purge-policies/42 \
  -H "X-Admin-Key: $ADMIN_SECRET" \
  -H 'Content-Type: application/json' \
  --data "$(jq -n --rawfile t ~/.dsh/prompt-inject.md \
      '{enabled:true, mode:"enforce", target:"system", template:$t}')"
```

## TraeCN 专项

TraeCN 上游接收自己的 chat 载荷，不接收 Responses 原始请求。网关翻译时把 `instructions`
转为 system 消息。流式、非流式和旁路模式的回归测试检查的是 TraeCN 上游实际收到的请求。

## 和既有提示词过滤器的关系

已接入提示词过滤器的协议先改写、再按现有协议与内容层策略检查，之后翻译并转发。
是否扫描系统指令、命中后是否只记审计，仍由过滤器决定。签名校验使用原始入站载荷。
原生 Gemini 原先未接入提示词过滤器，本次不改变它的过滤行为。

## 验证

```
go test ./internal/purgeprompt
go test ./proxy -run 'Purge|TraeCN'
go test ./admin ./database -run PurgePolicy
npm --prefix frontend run test:prompt-injection
```

PostgreSQL 测试需要通过 `CODEX2API_TEST_POSTGRES_DSN` 指定隔离测试数据库。

## 界面

管理台新增「提示词注入」页（`/admin/prompt-injection`），与 Prompt 检查页并列在导航中：

- 上方选择绑定对象（全局默认或具体 Key）、启用开关、模式和模板标记
- 中间是模板文本框，直接粘贴 `prompt-inject.md`
- 「预览渲染」显示网关生成的系统指令和服务端计算的字节数，不落库
- 下方表格列出所有已配置策略（不含模板正文）

三种语言的文案已就位（`zh` / `en` / `zh-TW`）。

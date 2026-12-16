# API

TimelyNotify Server HTTP API 参考。兼容上游 Bark V1（URL 路径参数推送）与 V2（JSON RESTful 推送）API，并扩展了 HarmonyOS 推送、设备注册、Gotify 兼容监控、MCP 等接口。

> 地址中的 `18080` 是容器对外映射端口（`-p 18080:8080`）。若直接运行二进制（默认监听 `0.0.0.0:8080`），请使用 `8080`。

## 目录

- [通用响应格式](#通用响应格式)
- [认证](#认证)
- [限流](#限流)
- [推送](#推送)
  - [POST /push（V2 单设备推送）](#post-pushv2-单设备推送)
  - [POST /push（V2 批量推送）](#post-pushv2-批量推送)
  - [V1 兼容推送（路径参数）](#v1-兼容推送路径参数)
  - [Push 字段参考](#push-字段参考)
  - [多平台扇出](#多平台扇出)
  - [通知删除（delete，Bark 兼容）](#通知删除deletebark-兼容)
  - [参数优先级](#参数优先级)
  - [HarmonyOS 推送](#harmonyos-推送)
- [设备注册](#设备注册)
  - [POST /register](#post-register)
  - [GET /register（兼容旧客户端）](#get-register兼容旧客户端)
  - [GET /register/:device\_key（校验存在）](#get-registerdevice_key校验存在)
- [Gotify 兼容监控（设备级）](#gotify-兼容监控设备级)
  - [GET /:device\_key/version](#get-device_keyversion)
  - [GET /:device\_key/message](#get-device_keymessage)
  - [DELETE /:device\_key/message](#delete-device_keymessage)
  - [DELETE /:device\_key/message/:id](#delete-device_keymessageid)
  - [GET /:device\_key/stream（WebSocket）](#get-device_keystreamwebsocket)
- [MCP 接口](#mcp-接口)
  - [ALL /mcp](#all-mcp)
  - [ALL /mcp/:device\_key](#all-mcpdevice_key)
- [杂项](#杂项)
  - [GET /](#get-)
  - [GET /ping](#get-ping)
  - [GET /healthz](#get-healthz)
  - [GET /version](#get-version)
  - [GET /info](#get-info)
  - [GET /metrics](#get-metrics)
- [多语言示例](#多语言示例)

***

## 通用响应格式

绝大多数接口统一返回 `CommonResp`：

| 字段        | 类型     | 必返 | 说明                                                                       |
| --------- | ------ | -- | ------------------------------------------------------------------------ |
| code      | int    | 是  | 业务码，成功 `200`，失败与 HTTP 状态码一致（`400`/`401`/`410`/`418`/`429`/`500`/`503` 等） |
| message   | string | 是  | `"success"` 或错误描述                                                        |
| data      | any    | 否  | 附加数据，失败或无数据时省略（`omitempty`）                                              |
| timestamp | int    | 是  | unix 秒级时间戳                                                               |

成功示例：

```json
{"code":200,"message":"success","timestamp":1700000000}
```

带 data 的成功示例（注册返回）：

```json
{
  "code": 200,
  "message": "success",
  "timestamp": 1700000000,
  "data": {
    "key": "ynJ5Ft4atkMkWeo2PAvFhF",
    "device_key": "ynJ5Ft4atkMkWeo2PAvFhF",
    "device_token": "<token>",
    "platform": "ios"
  }
}
```

失败示例：

```json
{"code":400,"message":"device key is empty","timestamp":1700000000}
```

> 例外：`GET /`、`GET /healthz` 返回纯文本 `"ok"`；`GET /:device_key/version` 返回 `{"version":"..."}`；`GET /info` 返回扁平 JSON；`GET /metrics` 返回 Prometheus 文本格式。

***

## 认证

服务有三层并存、互不覆盖的认证机制：

### 1. 无认证（默认）

`/push`、`/:device_key`（V1 兼容推送）、`/register`、`/mcp*` 默认不要求任何认证。`device_key` 本身就是凭证，需保证其私密性。未配置 Basic Auth 时，启动会在日志打印醒目 WARN 横幅提示。

推送业务日志中的 `title`、`subtitle`、`body`、`markdown`、`copy`、`data`、`ciphertext` 等文本字段仅记录字符数（例如 `[len=6]`）；`inboxContent` 等数组和嵌套对象仅记录元素数或字段数，不记录内部值。`POST /register` 的 `device_key` 在业务日志中间脱敏。GET 请求 URL 中的 `markdown`、`copy` 查询参数在服务端访问日志中也仅显示字符数。请注意，反向代理等外部组件可能仍会记录原始 URL，应单独配置日志脱敏。

### 2. Basic Auth（可选全局门禁）

通过 `--user`/`--password` 或 `BARK_SERVER_BASIC_AUTH_USER/PASSWORD` 开启。开启后，非白名单路径必须携带 `Authorization: Basic base64(user:password)`，否则返回 `418 I'm a teapot`。

**白名单路径**（豁免 Basic Auth）：

| 分类  | 路径                                                | 说明                                |
| --- | ------------------------------------------------- | --------------------------------- |
| 全局  | `/ping`、`/register`、`/healthz`、`/info`            | 探测/注册/基本信息                        |
| 设备级 | `/:device_key/version`                            | Gotify 设备探测                       |
| 设备级 | `/:device_key/message`、`/:device_key/message/:id` | Gotify 历史（仍需 client token）        |
| 设备级 | `/:device_key/stream`                             | Gotify WebSocket（仍需 client token） |
| 根   | `/`                                               | 中间件挂载于 `Use("/+")`，不匹配零段根路径       |

> 匹配按精确路径/子路径，禁止前缀模糊匹配（避免 `/messageevil` 类路径被放行）。

**非白名单路径**（开启 Basic Auth 后必须携带凭据）：`/push`、`/:device_key` 及其子路径（V1 兼容推送）、`/mcp`、`/mcp/:device_key`、`/version`、`/metrics`。

```sh
# user:password → base64 → 头值
curl -u admin:secret "http://127.0.0.1:18080/info"
curl -H "Authorization: Basic YWRtaW46c2VjcmV0" "http://127.0.0.1:18080/info"
```

### 3. Client Token（Gotify 设备级鉴权）

设备级 `/:device_key/message`、`/:device_key/stream` 必须携带 client token，否则返回 `401 unauthorized`。三种携带方式按优先级从高到低：

| 优先级   | 来源       | 示例                                    |
| ----- | -------- | ------------------------------------- |
| 1（最高） | query 参数 | `?token=<clientToken>`                |
| 2     | 请求头      | `X-Gotify-Key: <clientToken>`         |
| 3     | 请求头      | `Authorization: Bearer <clientToken>` |

同时携带时取第一个非空值。client token 生成方式见 [TOKENS.md](TOKENS.md)。

### 三者关系

- **Basic Auth 是包级"能否进入"门禁**（按白名单放行）。
- **Client Token 是接口内"你是谁"鉴权**（Basic Auth 放行后才校验）。
- `Authorization` 头只有一个，Basic 与 Bearer **不能同时放入**：带 `Authorization: Bearer <clientToken>` 会被 Basic 门禁直接拒绝（418）；过门禁请带 `Authorization: Basic <...>`，接口内鉴权改用 `?token=` 或 `X-Gotify-Key` 头（不占用 `Authorization`，与 Basic 可并存）。

***

## 限流

基于令牌桶，按客户端 IP 限流。通过 `--rate-limit-ip`/`BARK_SERVER_RATE_LIMIT_IP`（每秒请求数）、`--rate-limit-burst`（桶大小，默认等于 ip）、`--rate-limit-push`（是否对推送端点也限流）配置。

| 端点                              | 是否限流  | 触发条件                         |
| ------------------------------- | ----- | ---------------------------- |
| `/register`（GET/POST）           | 始终限流  | 配置 `--rate-limit-ip > 0` 即生效 |
| `/mcp`、`/mcp/:device_key`       | 始终限流  | 同上                           |
| `/push`、`/:device_key`（V1 兼容推送） | 默认不限流 | 仅当 `--rate-limit-push` 开启才限流 |

超限返回 `429 {"code":429,"message":"rate limit exceeded, retry later","timestamp":...}`。

***

## 推送

推送是核心接口。V2 走 `POST /push` JSON 请求体；V1 走 `GET/POST /:device_key[/:title...]/:body` URL 路径参数。服务端按 `Content-Type: application/json` 自动路由到 V2，否则 V1。

### POST /push（V2 单设备推送）

推送一条通知到 `device_key` 对应的所有有效平台（默认扇出，见 [多平台扇出](#多平台扇出)）。

**请求**

| 字段           | 类型                                       | 必填 | 说明                                                         |
| -------------- | ------------------------------------------ | ---- | ------------------------------------------------------------ |
| device\_key    | string                                     | 是\* | 目标设备 key（与 `device_keys` 二选一）                      |
| body           | string                                     | 否   | 通知正文（全空时自动填 `"Empty Message"`）                   |
| title          | string                                     | 否   | 通知标题（字体比正文大），为空时，鸿蒙端自动填 `"订阅通知"`、iOS 端自动填 `"Bark"` |
| subtitle       | string                                     | 否   | 通知副标题，设置了 `subtitle` 之后 `title` 和 `body` 必填    |
| platform       | string                                     | 否   | 收窄到指定平台：`ios` 或 `harmony`。省略则扇出到所有有效平台 |
| 其他 Push 字段 | 见 [Push 字段参考](#push-字段参考) | 否   | level/sound/badge/icon/url 等                |

\* 单设备推送必填 `device_key`，批量推送改用 `device_keys`。

```sh
curl -X POST "http://127.0.0.1:18080/push" \
     -H 'Content-Type: application/json; charset=utf-8' \
     -d '{
  "device_key": "ynJ5Ft4atkMkWeo2PAvFhF",
  "title": "bleem",
  "body": "Test Bark Server",
  "badge": 1,
  "sound": "minuet",
  "icon": "https://day.app/assets/images/avatar.jpg",
  "group": "test",
  "url": "https://mritd.com"
}'
```

**响应（成功）**

```json
{"code":200,"message":"success","timestamp":1700000000}
```

**响应（失败）**

| HTTP 状态 | 触发条件                                          |
| ------- | --------------------------------------------- |
| 400     | `device_key` 为空 / 设备不存在 / 无有效 token / 请求体解析失败 |
| 500     | 推送失败（APNs/华为错误码非 2xx）                         |

```json
{"code":400,"message":"device key is empty","timestamp":1700000000}
```

### POST /push（V2 批量推送）

一次请求向多个 `device_key` 各推一条。每个设备独立推送，返回逐设备结果。

**请求**

| 字段           | 类型                                       | 必填 | 说明                           |
| -------------- | ------------------------------------------ | ---- | ------------------------------ |
| device\_keys   | string\[] 或逗号分隔字符串                 | 是   | 目标设备 key 列表              |
| 其他 Push 字段 | 见 [Push 字段参考](#push-字段参考) | 否   | 公共参数，对每个设备都推送一份 |

```sh
curl -X POST "http://127.0.0.1:18080/push" \
     -H 'Content-Type: application/json; charset=utf-8' \
     -d '{
  "title": "batch",
  "body": "Test Bark Server",
  "device_keys": ["ynJ5Ft4atkMkWeo2PAvFhF", "nysrshcqielvoxsa"]
}'
```

**响应**：HTTP 200，`data` 为数组，每项含 `code`、`device_key`，失败时额外带 `message`：

```json
{
  "code": 200,
  "message": "success",
  "timestamp": 1700000000,
  "data": [
    {"code": 200, "device_key": "ynJ5Ft4atkMkWeo2PAvFhF"},
    {"code": 500, "device_key": "nysrshcqielvoxsa", "message": "push failed: ..."}
  ]
}
```

> 批量上限由 `--max-batch-push-count` 控制（默认 `-1` 无限）。超限返回 `400 batch push count exceeds the maximum limit: N`。

### V1 兼容推送（路径参数）

老式 Bark 客户端走路径参数，段顺序固定。GET/POST 均支持：

| 路径形态                              | 说明                                       |
| ------------------------------------- | ------------------------------------------ |
| `/:device_key`                        | 仅 key，正文为空（自动填 "Empty Message"） |
| `/:device_key/:body`                  | key + 正文                                 |
| `/:device_key/:title/:body`           | key + 标题 + 正文                          |
| `/:device_key/:title/:subtitle/:body` | key + 标题 + 副标题 + 正文                 |

路径段会 `url.QueryUnescape` 解码，其余参数可走 query 或 form-data。

```sh
# 经典 Bark URL：GET /:device_key/:title/:body
curl "http://127.0.0.1:18080/ynJ5Ft4atkMkWeo2PAvFhF/%E6%A0%87%E9%A2%98/%E6%AD%A3%E6%96%87"

# POST 形式 + 额外 query 参数
curl -X POST "http://127.0.0.1:18080/ynJ5Ft4atkMkWeo2PAvFhF/hello?sound=minuet&group=test"
```

**响应**：同 [V2 单设备推送](#post-pushv2-单设备推送)。

### Push 字段参考

V2 请求体 / V1 query+form 共用的推送字段（小写键名），按 Bark 官方分类组织：

#### 内容

| 字段     | 类型   | iOS                                                          | HarmonyOS |
| -------- | ------ | ------------------------------------------------------------ | --------- |
| title    | string | 推送标题，显示在通知卡片的第一行；不传时通知只显示正文，服务端自动填 `"Bark"` | 同 iOS，服务端自动填 `"订阅通知"` |
| subtitle | string | 推送副标题，显示在标题下方、正文上方的较小字号位置，适合放来源、状态之类的补充信息；不传则不显示这一行。设置了 `subtitle` 之后 `title` 和 `body` 必填 | 同 iOS（但系统通知卡片不会显示，仅在 App 里显示） |
| body     | string | 推送正文，通知卡片上的主要内容；全空时服务端自动填 `"Empty Message"` | 同 iOS |
| markdown | string | 非空时优先于 `body`；服务端透传原文，由 Bark 客户端解析系统通知并在 App 历史中保留 Markdown | 非空时服务端生成纯文本供系统通知、列表、搜索和复制全文使用，原文保留供 App 详情渲染 Markdown；解析后无内容则回退 `body`。链接和图片在纯文本中保留地址 |

#### 设备

| 字段        | 类型             | 说明                                                         |
| ----------- | ---------------- | ------------------------------------------------------------ |
| device_key  | string           | 推送目标设备的 key，作用和 URL 路径里的 key 一样；V2 JSON 且路径为 `/push` 时放在请求体中，与 `device_keys` 二选一 |
| device_keys | string\[]        | key 数组，一次推送给多台设备，仅支持 JSON 请求；批量上限由 `--max-batch-push-count` 控制（默认 `-1` 无限） |

#### 展示与分组

| 字段  | 类型    | iOS                                                          | HarmonyOS                                                    |
| ----- | ------- | ------------------------------------------------------------ | ------------------------------------------------------------ |
| group | string  | 对消息分组，同一个 `group` 的推送在系统通知中心和历史记录里归到一组；可在 App 历史消息列表按分组查看，长按或下拉系统通知横幅可对分组静音，静音期间该分组的推送不亮屏提醒 |    系统通知中心不支持分组，仅在 App 里显示分组    |
| icon  | string  | 自定义通知图标，填图片 URL，设置后替换通知里默认的 Bark 图标；图标自动缓存在本机，同一 URL 只下载一次，之后即使图片地址不可用也能正常显示，首次下载超过 10 秒会退回默认图标；需 iOS 15+ | 通知图 URL，会在通知卡片右侧显示（如果华为后期开放可能放到左侧图标右下角），客户端列表/详情作为左侧图标显示 |
| image | string  | 推送图片的 URL，收到推送后展开通知即可看到大图，App 历史记录里也会显示；图片自动缓存在本机，下载超过 10 秒时这条推送不带图片显示 | `icon` 为空时，显示到通知卡片右侧，客户端列表作为右侧缩略图、详情作为正文大图显示。华为会自动校验图片，要求 HTTPS，支持 PNG/JPG/JPEG/BMP/WEBP，总字节数不超过 192KB |
| badge | integer | App 图标角标数，直接设置成传入的值，不会在原有数字上累加；传 `0` 会清除角标，同时清掉通知中心里该 App 的通知 | 可改 App 图标右上角数字，传 `0` 清除角标          |

#### 提醒与铃声

| 字段   | 类型    | iOS                                                          | HarmonyOS                                                    |
| ------ | ------- | ------------------------------------------------------------ | ------------------------------------------------------------ |
| level  | string  | 推送级别：`active`（默认，立即亮屏显示）/`timeSensitive`（时效性通知，专注模式下也能显示）/`passive`（仅加入通知列表，不亮屏提醒）/`critical`（重要警告，静音模式下也响铃）；`critical` 需在 App 内授权「重要警告」，未授权时降级为普通通知，铃声音量由 `volume` 控制。需 iOS 15+ | `active` 正常发送；`passive` 不调用华为 Push V3，只写服务端历史，待客户端同步；`timeSensitive`、`critical` 暂降级为普通 `active` 通知，不具备特殊提醒权益。历史中保留原始 `level` |
| volume | string  | 重要警告（`level=critical`）的通知音量，取值范围 0-10，不传默认 5；只在重要警告时生效，普通推送的音量由系统控制，不受这个参数影响 | -        |
| call   | string  | 传 `"1"` 时把通知铃声循环播放 30 秒（默认只响一次），用于强提醒场景；配合 `sound` 指定铃声，与 `level=critical` 一起用时可用 `volume` 调整音量 | 真值时映射为 `soundDuration=30`，即铃声循环播放 30 秒；需同时传 `sound`，未传 `sound` 时忽略；显式传入正的 `soundDuration` 时以显式值为准 |
| sound  | string  | 推送使用的铃声名称，例如 `minuet`（自动补 `.caf` 后缀）；App 内置铃声和自己导入的铃声都可用，导入铃声需 `.caf` 格式、不超过 30 秒，在 App 内铃声设置导入；不传时使用 App 设置里的默认铃声，名称不存在时回退默认提示音；内置铃声列表见 [Bark Sounds](https://github.com/Finb/Bark/tree/master/Sounds) | 铃声名与 Bark 一致，自动补 `.mp3` 后缀 |

#### 复制与跳转

| 字段   | 类型   | iOS                                                          | HarmonyOS                                                    |
| ------ | ------ | ------------------------------------------------------------ | ------------------------------------------------------------ |
| copy   | string | 指定复制推送时复制的内容，比如只复制正文里的验证码；不传这个参数时，复制到的是推送正文 | 详情页 action 区在最左侧显示"复制"按钮（仅 copy 时独占整行，与 url 并存时三项等宽）；autoCopy 触发时优先复制此字段，为空则回退复制 body；可放入加密载荷 |
| url    | string | 点击推送时跳转的 URL，支持 URL Scheme 和 Universal Link；`http`/`https` 链接优先用 Universal Link 打开，失败时用 Safari，其他 Scheme 直接交给系统处理 | 点击跳转到指定 URL |
| action | string | 传 `alert` 时，点击推送打开 App 会弹出操作弹窗，可复制推送内容或分享；传 `none` 时只打开 App，不跳转到具体页面，其他值按默认行为处理；同时传了 `url` 时优先按 `url` 跳转 | `alert`（默认）同步并打开对应通知详情；单服务器视图会切到来源服务。`none` 只打开通知首页；`url` 优先。未归档、过期或来源不可用时停留首页并提示 |

#### 加密

| 字段       | 类型   | iOS                                                          | HarmonyOS                                                    |
| ---------- | ------ | ------------------------------------------------------------ | ------------------------------------------------------------ |
| ciphertext | string | 加密推送的 Base64 密文：推送内容对 Bark 服务器和苹果 APNs 都不可见，只有本机 App 能解密；密文里可放 `title`、`subtitle`、`body`、`sound`、`group`、`badge` 等参数（加密方法见 [推送加密](https://bark.day.app/#/encryption)）；解密失败时通知内容显示 `Decryption Failed` | 通知卡片显示安全占位通知；归档与非归档使用不同提示文案，服务端不解密；App 中能看到解密信息 |
| iv         | string | 加密时使用的随机 IV 值，需一并传给服务器；ECB 可省略 | 同 iOS            |

#### 保存与管理

| 字段      | 类型             | iOS                                                          | HarmonyOS                                                    |
| --------- | ---------------- | ------------------------------------------------------------ | ------------------------------------------------------------ |
| id        | string / integer | 通知唯一标识：使用相同的 `id` 时，新推送会**更新替换**原通知（不重复堆叠，适合进度/状态类）；`delete` 删除通知也靠它定位<br/>需 Bark v1.5.2、bark-server v2.2.5 以上；官方 App 要求 JSON 传参使用字符串，本服务端会把数字 id 归一化为字符串下发，故 V2 JSON 传字符串或整数均生效，服务端保留整数的精确十进制形式<br/>传 `id` 时监控流（`/:device_key/message`）中同一 `device_key` + `extras.id` 的消息会被覆盖（保留原消息 ID），不传 `id` 则追加新消息 | integer 映射 `notification.notifyId`（int，范围 `[0, 2147483647]`），相同 `id` 的通知会互相覆盖；非数字 `id` 被忽略（由 Push Kit 自动生成标识）；也是 `delete` 删除模式的目标 notifyId（见 [通知删除](#通知删除deletebark-兼容)） |
| isArchive | string           | 是否把这条推送保存到 App 的历史记录：传 `1` 保存，传其他值不保存；不传时按 App 内的设置决定，默认为保存 | 同 iOS；未归档的普通通知不写历史，但 `level=passive` 为保证可同步仍写服务端历史。未归档的加密通知会暂存至客户端成功同步并删除远端，不在本地保留 |
| ttl       | integer          | 已保存推送的有效期（秒），只对保存到历史记录的消息生效；到期后 App 自动删除这条历史记录，同时移除通知中心里对应的推送；适合只在一段时间内有意义的消息，比如验证码、临时告警 | 同 iOS；正整数秒数随历史同步到客户端，客户端按推送时间计算过期时间并清理本地记录 |
| delete    | string           | 传 `"1"` 时**删除指定通知**：同时从系统通知中心和 Bark App 历史记录里移除，需搭配 `id` 使用；指令经静默推送（ContentAvailable）下发，需在系统设置里为 Bark 开启「后台 App 刷新」，否则无效 | 真值时**删除**相同 `id` 的通知（华为 v1 `messages:revoke`，需正整数 `id`）；短路整条推送链路——忽略其它所有参数、不写监控流。见 [通知删除](#通知删除deletebark-兼容) |

#### 扩展字段

跨平台自有能力与 HarmonyOS 特有字段，不在 Bark 官方参数目录中：

| 字段           | 类型      | iOS            | HarmonyOS                                                    |
| -------------- | --------- | -------------- | ------------------------------------------------------------ |
| autoCopy       | string    | `1` 时自动复制 | `1` 时客户端同步到新通知后自动复制最新一条到剪贴板并 Toast 提示：仅非首次历史同步才触发、通知产生 5 分钟内有效、同一轮多条只取时间最新的一条（时间相同取 id 最大），避免打开 App 时积压的旧验证码覆盖剪贴板；首轮其余消息可在通知详情手动复制。**后台不触发**：App 在后台被系统冻结/未启动时，无法拉取消息并执行复制，需用户切回前台（或点系统通知跳进 App）才会触发；要实现"推送到达即复制"需 Push Kit `push-type: 2` 扩展通知权益，普通应用暂申请不到 |
| soundDuration  | integer   | -              | 通知铃声时长（单位秒），仅同时传了 `sound` 才生效，取值范围 `[1, 60]`（超出自动截断为 60），铃声不足该时长会循环播放；不传时铃声超过 30 秒截断 |
| foregroundShow | `string`  | -              | 普通通知默认 `1`，非空 `ciphertext` 的加密通知默认 `0`；显式传值时以传值为准。`1` 表示应用在前台也展示通知，其它值表示前台不展示 |
| inboxContent   | `string[]`| -              | 多行消息（客户端展示时优先于 `body`）：例<br />`"inboxContent": ["1. 通知栏消息样式", "2. 通知栏消息提醒方式和展示方式", "3. 通知栏消息语言本地化"]`；传该字段时自动携带 `style=3`（收件箱样式），无需单独传 `style`；未传 `body` 时服务端以换行拼接各行作为正文，显式传入的 `body` 不会被替换 |
| data           | `string`  | -              | 自定义数据载荷                                               |

> 表外字段原样透传为 APNs 自定义字段（`payload.custom`），key 转小写。

#### HarmonyOS 加密推送安全占位通知

请求包含非空 `ciphertext` 时，iOS 仍沿用 Bark/APNs 加密字段；HarmonyOS 因普通应用无法取得 `push-type: 2` 扩展通知权益，直接使用普通 `push-type: 0` 通知：

- 缺省或 `isArchive=1`：标题为 `[订阅] 加密通知`，正文为 `请打开及时通知查看加密内容`；
- 显式关闭归档：标题为 `[订阅] 加密即时通知`，正文为 `请打开及时通知解密并查看，此通知不会保存到历史记录`；
- 通知栏展示的标题/正文为安全占位文案，不含原始标题、正文、图标、内容图、链接或 inbox 内容；`ciphertext` 与 `iv` 随点击透传数据（clickAction data）下发——密文本身不可读、Key 只在设备本地——客户端点击后无需网络同步即可本地解密渲染详情；密文过大超出 4096 字节推送体积预算（不含 token，与通知正文共享）时自动整体省略，退化为同步后解密；
- 铃声、角标、前台展示设置和 `notifyId` 仍然生效；未显式传 `foregroundShow` 时默认 `0`，显式传值优先；
- `ciphertext` 与 `iv` 保存在监控消息历史中，用户打开客户端后拉取并在本地解密；
- 服务端不持有加密 Key、不解析密文、不解密消息。

> 后台到达即解密/复制的能力限制：Push Kit `push-type: 2` 扩展通知（类似 iOS Bark Notification Service Extension）能让系统在通知展示前唤醒独立扩展进程做解密、`autoCopy` 等处理，**不依赖主 App 是否启动**。但该权益目前普通应用申请不到，因此 App 在后台被冻结/未启动时无法触发解密或自动复制，必须等用户切回前台（或点系统通知跳进 App）后由客户端主动拉取并处理。

`ciphertext` 为空时保持现有普通通知行为。该降级保证没有扩展通知权益时仍能可靠收到通知，但系统通知栏无法在展示前显示解密后的内容。

### 多平台扇出

同一 `device_key` 可同时绑定 iOS 与鸿蒙两条记录（数据库按 `(key, platform)` 唯一约束）。推送时默认**扇出到该 key 下所有有效平台**：

- 并发投递（`sync.WaitGroup`），**任一平台成功即返回 200**；
- 全部失败才返回 500，并带最后一次失败的错误码；
- 失效 token 按平台定向清理（`ClearDeviceTokenByKeyAndPlatform`），不会跨平台误清；
- 推送历史只记录一次（gotify 监控流），与平台数无关。

例外：Harmony `level=passive` 以历史写入作为该平台的投递结果，不调用华为接口；写入失败时该平台失败，只有 Harmony 目标时返回 500。同一 Key 若还有 iOS 目标，iOS 仍照常走 APNs，任一平台成功即可返回 200。

**收窄到指定平台**：在推送体里带 `"platform": "ios"` 或 `"platform": "harmony"`，仅推该平台记录。`platform` 是**收窄**而非覆盖——只选择投递哪些已绑定记录，不会改写存储的平台字段。

### 通知删除（delete，Bark 兼容）

推送请求带真值 `delete` 参数时，**不发送新通知**，而是删除之前用相同 `id` 发出的通知（Bark 标准语义，需搭配 `id` 使用）。删除**短路整条推送链路**：忽略其它所有推送参数（title/body/sound/…），且**不写 gotify 监控流**：

```sh
# V2 JSON（"delete":1 / "delete":true / "delete":"1" 均可）
curl -X POST http://127.0.0.1:18080/push -H 'Content-Type: application/json' \
  -d '{"device_key":"<your key>","delete":1,"id":12345}'

# V1 兼容路径（裸 ?delete、delete=1、delete=true 均视为真）
curl "http://127.0.0.1:18080/<your key>?delete=1&id=12345"
```

约定：

- **`id` 必填且必须是正整数**——即原推送携带的 `id`（V3 notifyId / Bark id）；原推送未带 `id` 则无法定位要删除的通知。缺失、非数字或非正数返回 400；
- **鸿蒙目标**：调用华为 v1 `messages:revoke` 撤回相同 `id`（华为 notifyId）的通知——**尚未下发到端侧或已展示但未点击**的通知会被移除；
- **iOS 目标**：Bark 原生行为——经静默推送（ContentAvailable）下发，Bark App 删除相同 `id` 的通知（**同时移除系统通知中心与 App 历史记录**）；需在系统设置里为 Bark 开启「后台 App 刷新」，否则无效；
- 同一 key 同时绑定 iOS 与鸿蒙时，一次 `delete=1` 两端同时删除；**任一平台成功即返回 200**，全部失败才 500；该 key 下无任何有效目标（含 `platform` 收窄后无目标）时返回 400；
- **服务端历史同步删除**：无论平台投递成败，服务端同时删除该 `device_key` 下 `extras.id` 相同的历史消息（客户端尚未同步则永远收不到），并写入一条按 `extras.id` 删除的流水记录（见下文 `deletions` 信封的 `extraIds`），已同步该消息的客户端在下轮 `deletedSince` 同步时据此删除本地副本；历史按 `device_key` 共享，故 `platform` 收窄投递平台不影响该清理；
- 鸿蒙撤回端点为华为 v1 `messages:revoke`，URL 中的应用级 **Client ID** 与发送端点（v3 `projectId`）不同，需在 `harmony/harmony_certs.go` 的 `clientID` 配置：取 AGC「项目设置 → 常规 → 应用信息 → **OAuth 2.0客户端ID(凭据)-Client ID**」（值等于 APP ID）。**注意不要填成项目级 Client ID**（即 `agconnect-services.json` 顶层 `client.client_id`，两种 ID 同页并存）——填成项目级会报 `80300002 No permission to send message to these tmIDs`；未配置时鸿蒙删除请求快速报错（iOS 静默推送不受影响），正常推送不受影响；
- 鸿蒙撤回请求体为扁平结构 `{"notifyId": <id>, "token": [...]}`，`push-type: 0`；失败时 80200001/80300007 视为失效 token，按平台定向清理鸿蒙记录；
- 批量推送与 MCP 接口同样支持 `delete` 参数（走同一条 `push()` 链路）；
- **端侧生效条件**：华为返回 `80000000` 只代表 Push 服务端**受理**删除请求，通知是否真正从通知栏移除取决于设备能力——支持 **Phone/Tablet/PC（HarmonyOS NEXT 5.1 及以上）**、Wearable（5.1.0(18)+）、TV（5.1.1(19)+）的**真机**；**DevEco 模拟器（emulator）不处理已展示通知的删除指令**（API 照样返回成功，但通知保留；未下发/未展示的消息在模拟器上可拦下）。因此模拟器上「删除成功但通知还在」是平台限制，不是服务端问题，验证已展示消息删除请用真机；最可靠的用法是发错后**尽快删除**（趁消息未展示）。

### 参数优先级

三个取值来源按优先级低 → 高覆盖：

1. **请求体（body）** — V2 JSON 最低
2. **URL 查询参数（query）** — V1/V2 通用
3. **URL 路径参数（path）** — V1 路径段最高

例：`POST /:device_key/:title/:body?sound=minuet` body `{"sound":"alarm"}` 最终 `sound=minuet`（query 覆盖 body）+ `title`/`body` 来自路径（最高）。

### HarmonyOS 推送

推送鸿蒙设备与 iOS 使用完全相同的 API。

> **Harmony `level` 映射**：`active` 或省略时发送普通华为 V3 通知；`passive` 仅保存到服务端历史，不调用华为 V3，客户端下次同步后才能看到（不会即时提醒）；`timeSensitive` 和 `critical` 暂按 `active` 发送，不具备时效性/重要警告特权。V3 的 `clickAction` 统一使用 `actionType=0` 打开应用，并在 `data` 中传 `tn_action`、历史数据库实例 ID 和消息 ID；App 根据 `action` 决定是否打开详情。为让点击详情即时渲染，`data` 附带内容快照：明文通知为标题/正文（markdown 优先，键 `tn_title`/`tn_body`/`tn_md`），加密通知为 `ciphertext`/`iv`（键 `tn_ct`/`tn_iv`，密文本身不可读，Key 只在设备本地）。华为下行消息体（不含 token）上限 4096 字节，快照与通知正文共享预算，超出时明文截断、密文整体省略，客户端退化为本地查库/同步后展示。加密通知额外明传定位信息及用户显式提供的 `url`。后续获得特殊通知权益时可再调整级别实现。
>
> 华为 V3 场景化消息：`category` 默认 `SUBSCRIPTION`（需在 AGC 申请「通知消息自分类权益」并通过审核，否则降级 `MARKETING` 受每设备每日 2/5 条频控且自定义铃声失效）；普通通知的 `foregroundShow` 默认 `true`，加密通知默认 `false`，显式传值优先；`pushOptions.ttl` 默认 86400。

完整流程示例：

```sh
# 1. 注册鸿蒙设备
curl -X POST "http://127.0.0.1:18080/register" \
     -H 'Content-Type: application/json' \
     -d '{
  "device_key": "my-harmony-device",
  "device_token": "<harmony_push_token>",
  "platform": "harmony"
}'

# 2. 推送（与 iOS 推送格式完全相同）
curl -X POST "http://127.0.0.1:18080/push" \
     -H 'Content-Type: application/json' \
     -d '{
  "device_key": "my-harmony-device",
  "title": "鸿蒙测试通知",
  "body": "这是一条鸿蒙推送测试消息",
  "level": "active"
}'
```

## 设备注册

### POST /register

注册或更新设备。同一 `(device_key, platform)` 重新注册会更新 token；同 key 不同 platform 会新增记录（不覆盖彼此）。

**请求体**（JSON / form-data）

| 字段            | 类型     | 必填 | 说明                              |
| ------------- | ------ | -- | ------------------------------- |
| device\_key   | string | 否  | 设备 key，为空时由服务端生成并返回             |
| device\_token | string | 是  | APNs/华为 Push Kit token，长度 ≤ 160 |
| platform      | string | 否  | `ios` 或 `harmony`，默认 `ios`      |

兼容旧字段：`key`（→ `device_key`）、`devicetoken`（→ `device_token`），新请求应使用新字段名。

```sh
curl -X POST "http://127.0.0.1:18080/register" \
     -H 'Content-Type: application/json' \
     -d '{
  "device_key": "my-device",
  "device_token": "<push_token>",
  "platform": "ios"
}'
```

**响应**：HTTP 200，`data` 含生成的 key 信息：

```json
{
  "code": 200,
  "message": "success",
  "timestamp": 1700000000,
  "data": {
    "key": "my-device",
    "device_key": "my-device",
    "device_token": "<push_token>",
    "platform": "ios"
  }
}
```

**错误**

| HTTP | 触发条件                                                                    |
| ---- | ----------------------------------------------------------------------- |
| 400  | `device_token` 为空 / 长度 > 160 / `platform` 非 `ios` \|`harmony` / 请求体解析失败 |
| 500  | 数据库写入失败                                                                 |

### GET /register（兼容旧客户端）

老式 Bark 客户端走 query 参数注册，参数解析从 query string 而非 body，注册逻辑与 POST 完全相同。

**Query 参数**

| 字段            | 类型     | 必填 | 说明                         |
| ------------- | ------ | -- | -------------------------- |
| key           | string | 否  | 设备 key（兼容字段）               |
| device\_key   | string | 否  | 设备 key（新字段）                |
| devicetoken   | string | 是  | 设备 token（兼容字段）             |
| device\_token | string | 是  | 设备 token（新字段）              |
| platform      | string | 否  | `ios` 或 `harmony`，默认 `ios` |

```sh
curl "http://127.0.0.1:18080/register?key=my-device&devicetoken=<token>&platform=ios"
```

**响应**：同 [POST /register](#post-register)。

### GET /register/:device\_key（校验存在）

校验 `device_key` 是否已注册。

```sh
curl "http://127.0.0.1:18080/register/my-device"
```

**响应**

| 情况     | HTTP | Body                                                           |
| ------ | ---- | -------------------------------------------------------------- |
| 存在     | 200  | `{"code":200,"message":"success","timestamp":...}`             |
| 不存在    | 400  | `{"code":400,"message":"<err>","timestamp":...}`               |
| key 为空 | 400  | `{"code":400,"message":"device key is empty","timestamp":...}` |

***

## Gotify 兼容监控（设备级）

设备级 Gotify 兼容接口，仅暴露 `/:device_key/<suffix>` 形态。详见 [GOTIFY\_COMPAT.md](GOTIFY_COMPAT.md)。

### GET /:device\_key/version

设备级探测，返回 gotify 兼容服务的版本。

```sh
curl "http://127.0.0.1:18080/my-device/version"
```

**响应**（非 CommonResp 格式）：

```json
{"version":"v0.4.0","instanceId":"550e8400-e29b-41d4-a716-446655440000","instancePersistent":true}
```

`instanceId` 是 `gotify.db` 的数据库实例 UUID，首次打开旧数据库时自动补建并随数据库持久化；清空消息、重启不会改变它。`instancePersistent=false` 表示数据目录不可用、服务退化到内存，此 ID 仅在当前进程有效。客户端应以 `instanceId + device_key + 消息 id` 标识历史，不能单独使用自增 id。复制数据库文件会同时复制实例 ID，不应将两份独立运行的副本视为不同实例。

> 服务未初始化时返回 `503 {"code":503,"message":"gotify compat not initialized",...}`。

### GET /:device\_key/message

查询该设备的历史推送消息（按设备隔离）。需 client token 鉴权。支持客户端本地缓存的**向前增量同步**（`after`）与**删除事件同步**（`deletedSince`），二者自 **v0.7.0** 起提供。

**Query 参数**

| 字段 | 类型 | 默认 | 说明 |
| --- | --- | --- | --- |
| limit | int | 100 | 返回条数，min 1，max 200；`-1` 表示不限制，返回该设备全部现存消息（流式导出用，不可与 after/deletedSince 组合） |
| since | uint64 | 0 | 向后翻页：返回 id < since 的消息（消息按 id 倒序） |
| after | uint64 | 缺省 | **向前增量**：返回 id > after 的消息，**按 id 升序**（客户端顺序重放）；`after=0` 为合法首游标（从最早消息开始升序返回），仅**缺省**该参数时保持既有的"最新消息、id 倒序"行为；与 since、query、limit=-1 互斥 |
| deletedSince | uint64 | 缺省 | **删除事件游标**：响应顶层附带 `deletions` 信封（删除流水 id > 该游标，每页固定 500 条）；可与 after/since/query 任意组合，但不可与 limit=-1 组合 |
| query | string | 空 | 关键词查找：对 title+body 做不区分大小写的子串匹配，与 limit/since/deletedSince 可组合；带 query 时响应 `paging` 额外返回 `total`（该设备命中总数，不受 limit 截断影响） |
| token | string | 必填 | client token（鉴权用，优先级最高；也可用 `X-Gotify-Key` 头或 `Authorization: Bearer`） |

```sh
curl "http://127.0.0.1:18080/my-device/message?limit=100&since=0&token=<clientToken>"
# 或用头：curl -H "X-Gotify-Key: <clientToken>" "http://127.0.0.1:18080/my-device/message"
# 向前增量同步（升序）：
curl -H "X-Gotify-Key: <clientToken>" "http://127.0.0.1:18080/my-device/message?after=100&limit=200"
# 增量同步 + 删除事件一次拿：
curl -H "X-Gotify-Key: <clientToken>" "http://127.0.0.1:18080/my-device/message?after=100&deletedSince=305"
# 关键词查找（响应含 paging.total）：
curl "http://127.0.0.1:18080/my-device/message?query=cpu&limit=50&token=<clientToken>"
# 全量导出：
curl "http://127.0.0.1:18080/my-device/message?limit=-1&token=<clientToken>"
```

**响应**（gotify 分页信封，非 CommonResp）：

```json
{
  "instanceId": "550e8400-e29b-41d4-a716-446655440000",
  "instancePersistent": true,
  "paging": {"size": 2, "limit": 100, "since": 0, "hasMore": false},
  "messages": [
    {"id": 1, "device_key": "my-device", "title": "...", "body": "...", "...": "..."},
    {"id": 2, "device_key": "my-device", "title": "...", "body": "...", "...": "..."}
  ]
}
```

所有 `GET /:device_key/message` JSON 响应（含 `limit=-1` 流式导出）均携带顶层 `instanceId` 和 `instancePersistent`。旧客户端忽略新增字段；新客户端连接未升级的旧服务端时应保留原有同步兼容逻辑。

`paging` 字段：

| 字段 | 出现条件 | 说明 |
| --- | --- | --- |
| size / limit / since | 总是（流式导出除外，其 `paging` 在末尾） | 与既有 gotify 语义一致；带 after 时 since 回显为 0 |
| hasMore | **所有普通（非流式）响应都返回** | 翻页方向上是否还有更多消息：after/普通分页为精确值，query 查找为 `total > size`。旧客户端忽略未知字段，不受影响 |
| after | 仅带 after 时 | 回显请求的 after 游标 |
| total | 仅带 query 时 | 该设备命中总数（含 since 边界内的全部命中），不受 limit 截断 |

带 after 的响应示例（消息升序）：

```json
{
  "paging": {"size": 200, "limit": 200, "since": 0, "after": 100, "hasMore": true},
  "messages": [{"id": 101, "...": "..."}, {"id": 102, "...": "..."}]
}
```

**deletions 信封**（仅当请求带 `deletedSince` 时出现；不带时响应字节级与旧版一致，唯一差异是普通响应的 `paging` 恒多一个 `hasMore`）：

```json
{
  "paging": {"size": 2, "limit": 100, "since": 0, "hasMore": false},
  "messages": [ {"id": 101, "...": "..."} ],
  "deletions": {
    "ids": [12, 18],
    "purges": [250],
    "extraIds": [4242],
    "cursor": 305,
    "hasMore": false,
    "reset": false
  }
```

| 字段 | 说明 |
| --- | --- |
| ids | 本页「删除单条」事件对应的消息 id（升序）。来源包括：`DELETE /:id`、`ttl` 过期清扫、`--gotify-max-messages` 容量淘汰、`delete=1` 推送删除命中历史消息时 |
| purges | 本页「清空全部」事件的 ceiling（升序），即清空发生时刻该设备的最大消息 id；客户端删除本地所有 id ≤ ceiling 的缓存。多条时取 max 即可 |
| extraIds | 本页「按 extras.id 显式删除」事件对应的 `extras.id`（升序，int64）。来源仅 `delete=1` 推送删除（无论当时服务端是否还存在该消息都会记录）；已同步该消息的客户端据此删除本地以 `extras.id` 定位的副本 |
| cursor | 该设备删除流水当前最大 id。客户端持久化，下次作为 deletedSince；hasMore=true 时等于本页最后一条事件 id（用于翻页），终页为当前最大游标 |
| hasMore | 本页事件超过 500 条时为 true，用返回的 cursor 继续翻页直到 false（每页固定上限 500，与消息的 limit 无关） |
| reset | 客户端游标已落入流水保留期缺口（见下）：此时 ids/purges 必为空数组、cursor 为当前最大游标；客户端应**清空本地该设备缓存 → 用不带 after 的首页接口重新播种 → 以该 cursor 为基准增量** |

删除流水只记录最近 **30 天**：后台清理任务每天扫描，删除过期行之前会为每个受影响设备先插入一条 reset 哨兵，因此设备最老一条流水永远是「此前列史已不可考」标记。游标判定：

- `deletedSince=0`（首次同步基线）：ids/purges 为空、reset=false、cursor=当前最大 id（设备无任何流水时 cursor=0）。基线时刻之前的删除无需补——首次播种的消息快照本身就是删除后的状态；
- `deletedSince>0` 且小于该设备流水最小 id（存在缺口）：reset=true；
- 设备无任何流水记录：cursor=0、reset=false。

> 推送时带正整数 `ttl`（秒，V1 query/form 或 V2 JSON 字段均可，如 `{"ttl":60}`）的归档消息，现在会由服务端后台扫描（约每分钟一次）在过期后自动删除，并逐条写入删除流水（与手工删除同样出现在 `deletions.ids`）；同一逻辑 id（`id` 参数覆写）重新推送会刷新其过期时刻。此前 `ttl` 仅文档声明、服务端不执行删除。

> 普通分页请求不返回 `total`（避免额外全量扫描）；仅带 `query` 的查找请求返回。`query` 与 `limit=-1` 可组合（导出全部命中，此时 `total == size`）。
>
> **`limit=-1` 为分块流式响应**（chunked transfer）：服务端边遍历边逐条下发，内存占用与消息总量无关，上调 `--gotify-max-messages` 也不会放大单次导出成本。响应仍是一个合法 JSON 信封，但 `messages` 数组在前、`paging` 补在末尾（JSON 解析无影响），且恒含 `total`；流式响应不含 `hasMore`、`after` 与 `deletions`；流中途异常时响应会正常收尾并在 `paging.error` 标记 `"stream truncated"`。
>
> `query` 关键词会出现在访问日志的 URL 里（与其它 query 参数同等处理，仅 token 被脱敏），公网部署建议全程 TLS。

**客户端增量同步协议**

1. 首次接入：不带 after 拉首页（必要时用 since 向后翻页）播种本地缓存；同时以 `deletedSince=0` 获取基线 cursor 并持久化。
2. 轮询（如 15s/设备）：`?after=<本地最大消息id>&deletedSince=<持久化cursor>&limit=200`。
   - 消息按 id 升序顺序应用；返回条数 == limit 且 hasMore=true 时，以最后一条 id 作为新的 after 继续翻页，直到 hasMore=false；
   - 删除事件按页处理，hasMore=true 时用返回的 cursor 连续翻页；
   - 持久化消息最大 id 与删除 cursor（终页 cursor）。
3. 应用删除事件的顺序：先按 `ids` 逐条删除本地消息 → 再按 `purges`（取 max ceiling）裁剪本地 id ≤ ceiling 的消息 → 若 `reset=true`，跳过本页应用，直接清空该设备缓存并回到第 1 步重新播种。
4. 顺序安全性：消息 id 单调递增，purge 之后的新消息 id 必然大于 ceiling，故「先 ids 后 purges」与新消息增量互不冲突。

**错误**：未带或错误 token → `401 {"code":401,"message":"unauthorized",...}`；参数互斥/非法 → `400 {"code":400,"message":...,"timestamp":...}`，message 取值：

| 场景 | message |
| --- | --- |
| after 与 since 同时出现 | `after and since cannot be used together` |
| after 与 query 同时出现 | `after and query cannot be used together` |
| after 与 limit=-1 同时出现 | `after is not allowed with limit=-1` |
| deletedSince 与 limit=-1 同时出现 | `deletedSince is not allowed with limit=-1` |
| after/deletedSince 非数字、负数或溢出 | `invalid after parameter: "..."` / `invalid deletedSince parameter: "..."` |

服务未初始化 → `503`。

### DELETE /:device\_key/message

清空该设备的所有历史消息（不影响其他设备）。需 client token。

```sh
curl -X DELETE "http://127.0.0.1:18080/my-device/message?token=<clientToken>"
```

**响应**：`{"code":200,"message":"success","timestamp":...}`。

### DELETE /:device\_key/message/:id

删除该设备的单条消息。

| 路径参数         | 说明            |
| ------------ | ------------- |
| :device\_key | 设备 key        |
| :id          | 消息 id（uint64） |

```sh
curl -X DELETE "http://127.0.0.1:18080/my-device/message/42?token=<clientToken>"
```

**响应**

| 情况           | HTTP | Body                                                   |
| ------------ | ---- | ------------------------------------------------------ |
| 删除成功         | 200  | `success()`                                            |
| 消息不存在或不属于该设备 | 404  | `{"code":404,"message":"message not found",...}`       |
| id 非法        | 400  | `{"code":400,"message":"invalid message id: ...",...}` |
| 未授权          | 401  | `{"code":401,"message":"unauthorized",...}`            |

### GET /:device\_key/stream（WebSocket）

订阅该设备的实时推送流（仅该设备的消息）。需 client token（在 WebSocket 升级前校验，未授权返回 401 而非升级失败）。

```sh
# wscat 示例
wscat "ws://127.0.0.1:18080/my-device/stream?token=<clientToken>"
```

**协议**

- 升级为 WebSocket 后，服务端推送 bare gotify message JSON 帧（无事件/socketConnected 信封）。
- 客户端 ping：服务端回 pong 并重置 60s 读超时。
- 服务端每 45s 主动 ping（保活 NAT）。
- 读缓冲区上限 512 字节，60s 无读则断开。

**消息帧格式**：与 [GET /:device\_key/message](#get-device_keymessage) 返回的 message 对象同构。

***

## MCP 接口

通过 Streamable HTTP 暴露 `notify` 与 `delete_notification` 两个 MCP 工具（禁用 SSE 流以避免长连接，POST 直接返回 JSON）。服务端会对工具声明的参数执行输入 schema 校验。完整客户端配置、原始生命周期示例和结果文案见 [MCP.md](MCP.md)。

### ALL /mcp

通用 MCP 端点，`device_key` 必须作为工具参数传入。

### ALL /mcp/:device\_key

设备专属 MCP 端点，`device_key` 从 URL 路径预填，工具参数中可省略；即使传入也会被路径值覆盖。

### 标准调用流程

MCP 客户端会自动执行生命周期。手工调试时不能直接发送 `tools/call`，必须先：

1. 发送 `initialize`（`protocolVersion` 可为 `2025-11-25`），从响应头读取 `Mcp-Session-Id`；
2. 携带该 session 头发送 `notifications/initialized`；
3. 携带该 session 头调用 `tools/list` 发现工具；
4. 携带该 session 头调用 `tools/call`。

所有请求都使用请求头 `Content-Type: application/json` 与 `Accept: application/json, text/event-stream`。开启 Basic Auth 时，每个请求还要携带 `Authorization: Basic <base64(user:password)>`。可直接替换运行的完整 curl 示例见 [MCP.md](MCP.md#raw-streamable-http-example)。

### notify 工具参数

发送通知。传入相同整数 `id` 会覆盖可见通知及服务端历史中的同 `extras.id` 记录，适合进度/状态类通知。

| 参数            | 类型      | 必填                              | 说明                                            |
| --------------- | --------- | ------------------------------- | --------------------------------------------- |
| device\_key     | string    | `/mcp` 必填，`/mcp/:device_key` 不用 | 目标设备 key                                      |
| title           | string    | 否                               | 通知标题                                          |
| subtitle        | string    | 否                               | 通知副标题                                         |
| body            | string    | 否                               | 通知正文                                          |
| markdown        | string    | 否                               | 非空时优先于 `body`；iOS 由 Bark 客户端解析，鸿蒙系统通知与列表使用服务端生成的纯文本，详情使用原始 Markdown |
| level           | enum      | 否                               | `critical`/`active`/`timeSensitive`/`passive`；鸿蒙 `passive` 只写历史供客户端同步 |
| volume          | integer   | 否                               | critical 通知音量，0-10，默认 5                     |
| badge           | integer   | 否                               | App 图标角标数                                     |
| call            | string    | 否                               | `1` 时铃声持续 30 秒；鸿蒙映射为 `soundDuration=30`（需配合 `sound`，显式正数 `soundDuration` 优先） |
| sound           | string    | 否                               | 铃声名（iOS 自动补 `.caf`，鸿蒙自动补 `.mp3`）               |
| soundDuration   | integer   | 否                               | 鸿蒙通知铃声时长（秒），1-60，需配合 `sound` 使用               |
| icon            | string    | 否                               | 图标 URL                                        |
| image           | string    | 否                               | 图片 URL                                        |
| group           | string    | 否                               | 通知分组                                          |
| isArchive       | string    | 否                               | `1` 或省略时归档；`0` 不归档（加密鸿蒙通知仅暂存到同步完成） |
| ttl             | integer   | 否                               | 归档消息存活秒数；服务端和 Harmony 本地历史均会过期清理 |
| url             | string    | 否                               | 点击跳转 URL                                      |
| copy            | string    | 否                               | 待复制文本                                         |
| platform        | enum      | 否                               | `ios` 或 `harmony`；省略则扇出到该 key 绑定的所有平台 |
| id              | string/integer | 否                          | 通知标识；相同 id 覆盖通知和历史。后续删除需使用数字 id，数字取值 0-2147483647 |
| ciphertext      | string    | 否                               | 加密推送 Base64 密文                                 |
| iv              | string    | 否                               | 加密 IV                                         |
| action          | enum      | 否                               | `alert` 或 `none`；`url` 优先                     |
| autoCopy        | string    | 否                               | `1` 时客户端同步后自动复制 copy/body                   |
| foregroundShow  | integer   | 否                               | 鸿蒙前台展示：`1` 展示，`0` 不展示                     |
| inboxContent    | string[]  | 否                               | 鸿蒙收件箱样式多行内容                                |
| data            | string    | 否                               | 鸿蒙自定义数据载荷                                  |

schema 会校验已声明参数的类型、枚举和范围（例如 `platform` 只能是 `ios`/`harmony`，`badge` 必须是整数）。未声明的额外字段仍按 HTTP 推送 API 的自定义字段透传，以保持兼容。

### delete\_notification 工具参数

删除之前用相同正整数 `id` 发出的通知。

| 参数        | 类型    | 必填                              | 说明 |
| ----------- | ------- | ------------------------------- | ---- |
| device\_key | string  | `/mcp` 必填，`/mcp/:device_key` 不用 | 目标设备 key |
| id          | integer | 是                               | 原推送携带的正整数 id |
| platform    | enum    | 否                               | `ios` 或 `harmony`；省略则请求所有绑定平台删除 |

删除会请求鸿蒙撤回相同 `notifyId`、向 iOS 发送 Bark 静默删除推送，并删除该 `device_key` 共享历史里 `extras.id` 相同的记录（同时写入删除同步流水）。历史清理不受 `platform` 收窄影响。title/body/sound 等发送字段不属于该工具。为兼容手工构造的旧调用，`notify` 仍可由底层推送链路接受未声明的 `delete` 标志，但新客户端应使用 `delete_notification`。

### MCP 响应

标准 MCP `CallToolResult`。失败返回 `{"isError":true,"content":[{"type":"text","text":"..."}]}`；schema 校验失败会在文本中指出具体参数路径。成功文本会区分实际结果，例如：

- `Notification delivered: iOS delivered`
- `Notification accepted: HarmonyOS stored for sync (passive); iOS delivered`
- `Notification partially delivered: HarmonyOS failed; iOS delivered`
- `Notification deletion accepted: HarmonyOS revocation accepted; iOS deletion signal sent`
- 部分平台删除失败时使用 `Notification deletion partially accepted: ...`

***

## 杂项

### GET /

存活探测，返回纯文本 `"ok"`。根路径不在 Basic Auth 中间件挂载范围（`Use("/+")` 不匹配零段），无需凭据。

```sh
curl "http://127.0.0.1:18080/"
# => ok
```

### GET /ping

健康探测，返回 CommonResp 格式的 pong。

```sh
curl "http://127.0.0.1:18080/ping"
```

```json
{"code":200,"message":"pong","timestamp":1700000000}
```

### GET /healthz

健康检查端点，返回纯文本 `"ok"`，与 `/ping` 功能等价。

```sh
curl "http://127.0.0.1:18080/healthz"
# => ok
```

### GET /version

返回服务版本（CommonResp 格式），供 Bark/Hotify 客户端在推送前校验服务端身份。

```sh
curl "http://127.0.0.1:18080/version"
```

```json
{"code":200,"message":"success","timestamp":1700000000,"data":{"version":"v0.4.0"}}
```

- `data.version` 为构建时经 `-ldflags` 注入的版本，未注入时为空字符串。
- **不在 Basic Auth 白名单内**：开启 Basic Auth 后需携带凭据，否则 `418`。
- 与 `/:device_key/version`（设备级 gotify 探测，白名单放行，返回 `{"version":"..."}`）和 `/info`（扁平 JSON，含完整构建信息）的区别：`/version` 是全局端点，仅返回 version，使用统一 `CommonResp` 结构。

### GET /info

返回服务版本/构建信息（扁平 JSON，非 CommonResp）。

```sh
curl "http://127.0.0.1:18080/info"
```

**匿名请求**（或 Basic Auth 未开启）：

```json
{"version":"v0.4.0","build":"...","arch":"linux/amd64","commit":"..."}
```

**带有效 Basic Auth 凭据**：额外返回 `devices`（当前设备总数）：

```json
{"version":"v0.4.0","build":"...","arch":"linux/amd64","commit":"...","devices":42}
```

| 字段      | 说明                                   |
| ------- | ------------------------------------ |
| version | 程序版本                                 |
| build   | 构建日期                                 |
| arch    | 系统/架构（`runtime.GOOS/runtime.GOARCH`） |
| commit  | 提交号                                  |
| devices | 设备总数（仅有效 Basic Auth 凭据时返回）           |

### GET /metrics

Prometheus 指标端点（文本格式）。

```sh
curl "http://127.0.0.1:18080/metrics"
```

主要指标：

| 指标                                                | 类型      | 说明                                           |
| ------------------------------------------------- | ------- | -------------------------------------------- |
| `timelynotify_http_requests_total{method,status}` | counter | HTTP 请求计数，status 为粗粒度分类（`2xx`/`4xx`/`5xx` 等） |
| `timelynotify_active_streams`                     | gauge   | 当前活跃的 `/stream` WebSocket 连接数                |
| `go_*`、`process_*`                                | —       | 标准 Go/进程收集器                                  |

> **不在 Basic Auth 白名单内**：开启 Basic Auth 后需携带凭据。指标服务未初始化时返回 `503 {"code":503,"message":"metrics not initialized",...}`。

***

## 多语言示例

### golang

```go
package main

import (
  "bytes"
  "fmt"
  "io/ioutil"
  "net/http"
)

func sendPush() {
  json := []byte(`{"body": "Test Bark Server","device_key": "nysrshcqielvoxsa","title": "bleem", "badge": 1, "icon": "https://day.app/assets/images/avatar.jpg", "group": "test", "url": "https://mritd.com","sound": "minuet"}`)
  body := bytes.NewBuffer(json)

  client := &http.Client{}
  req, err := http.NewRequest("POST", "http://127.0.0.1:18080/push", body)
  if err != nil {
    fmt.Println("Failure : ", err)
  }
  req.Header.Add("Content-Type", "application/json; charset=utf-8")

  resp, err := client.Do(req)
  if err != nil {
    fmt.Println("Failure : ", err)
  }
  defer resp.Body.Close()

  respBody, _ := ioutil.ReadAll(resp.Body)
  fmt.Println("response Status : ", resp.Status)
  fmt.Println("response Headers : ", resp.Header)
  fmt.Println("response Body : ", string(respBody))
}
```

### python

```python
# pip install requests
import requests
import json

def send_request():
    try:
        response = requests.post(
            url="http://127.0.0.1:18080/push",
            headers={"Content-Type": "application/json; charset=utf-8"},
            data=json.dumps({
                "body": "Test Bark Server",
                "device_key": "nysrshcqielvoxsa",
                "title": "bleem",
                "sound": "minuet",
                "badge": 1,
                "icon": "https://day.app/assets/images/avatar.jpg",
                "group": "test",
                "url": "https://mritd.com"
            })
        )
        print('Response HTTP Status Code: {status_code}'.format(
            status_code=response.status_code))
        print('Response HTTP Response Body: {content}'.format(
            content=response.content))
    except requests.exceptions.RequestException:
        print('HTTP Request failed')
```

### java

```java
import java.io.IOException;
import org.apache.http.client.fluent.*;
import org.apache.http.entity.ContentType;

public class SendRequest {
  public static void main(String[] args) { sendRequest(); }

  private static void sendRequest() {
    try {
      Content content = Request.Post("http://127.0.0.1:18080/push")
        .addHeader("Content-Type", "application/json; charset=utf-8")
        .bodyString("{\"body\": \"Test Bark Server\",\"device_key\": \"nysrshcqielvoxsa\",\"title\": \"bleem\",\"url\": \"https://mritd.com\", \"group\": \"test\",\"sound\": \"minuet\"}", ContentType.APPLICATION_JSON)
        .execute().returnContent();
      System.out.println(content);
    }
    catch (IOException e) { System.out.println(e); }
  }
}
```

### nodejs

```js
const http = require('http');

const httpOptions = {
    hostname: '127.0.0.1',
    port: '18080',
    path: '/push',
    method: 'POST',
    headers: {"Content-Type": "application/json; charset=utf-8"}
};
httpOptions.headers['User-Agent'] = 'node ' + process.version;

const request = http.request(httpOptions, (res) => {
    let responseBufs = [];
    let responseStr = '';

    res.on('data', (chunk) => {
        if (Buffer.isBuffer(chunk)) {
            responseBufs.push(chunk);
        } else {
            responseStr = responseStr + chunk;
        }
    }).on('end', () => {
        responseStr = responseBufs.length > 0 ?
            Buffer.concat(responseBufs).toString('utf8') : responseStr;
        console.log('STATUS:', res.statusCode);
        console.log('HEADERS:', JSON.stringify(res.headers));
        console.log('BODY:', responseStr);
    });
})
.setTimeout(0)
.on('error', (error) => { console.log('ERROR:', error); });

request.write(JSON.stringify({
    device_key: "nysrshcqielvoxsa",
    body: "Test Bark Server",
    title: "bleem",
    sound: "minuet",
    url: "https://mritd.com",
    group: "test"
}));
request.end();
```

### php

```php
$curl = curl_init();
curl_setopt_array($curl, [
    CURLOPT_URL => 'http://127.0.0.1:18080/push',
    CURLOPT_CUSTOMREQUEST => 'POST',
    CURLOPT_POSTFIELDS => '{
  "title": "bleem",
  "device_key": "nysrshcqielvoxsa",
  "body": "Test Bark Server",
  "badge": 1,
  "sound": "minuet",
  "icon": "https://day.app/assets/images/avatar.jpg",
  "group": "test",
  "url": "https://mritd.com"
}',
    CURLOPT_HTTPHEADER => [
        'Content-Type: application/json; charset=utf-8',
    ],
]);
$response = curl_exec($curl);
curl_close($curl);
echo $response;
```

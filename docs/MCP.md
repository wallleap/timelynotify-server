# MCP

TimelyNotify supports the [Model Context Protocol (MCP)](https://modelcontextprotocol.io/) over Streamable HTTP, allowing AI agents (Claude Code/Desktop, Cherry Studio, VS Code, n8n, and similar clients) to send and delete notifications directly.

The interface is **platform-aware**. When a `device_key` is bound to both iOS and HarmonyOS, omitting `platform` fans out to both platforms and the request succeeds when at least one platform accepts it. Pass `"platform": "ios"` or `"platform": "harmony"` to narrow delivery to one platform. Successful tool results report which platform was delivered, failed, or stored for HarmonyOS passive synchronization.

SSE streaming is disabled on this deployment path; ordinary JSON responses are used for each POST.

## Endpoints

| Endpoint           | Description                                                                                                  |
| ------------------ | ------------------------------------------------------------------------------------------------------------ |
| `/mcp`             | Generic MCP endpoint. `device_key` is required in the tool arguments.                                        |
| `/mcp/:device_key` | Device-specific MCP endpoint. The `device_key` is fixed by the URL and is not required in the tool arguments. |

If `--url-prefix` is configured, put that prefix before `/mcp`.

## Tools

### `notify`

Sends a notification. Passing the same integer `id` again overwrites the visible notification and the matching server-side history entry, which is suitable for progress or status updates.

| Argument        | Type      | Required                                      | Description |
| --------------- | --------- | --------------------------------------------- | ----------- |
| `device_key`    | string    | `/mcp` only                                   | Target device key. |
| `title`         | string    | no                                            | Notification title. |
| `subtitle`      | string    | no                                            | Notification subtitle. |
| `body`          | string    | no                                            | Notification content. |
| `markdown`      | string    | no                                            | Markdown content; takes precedence over `body` where supported. |
| `level`         | enum      | no                                            | `critical`, `active`, `timeSensitive`, or `passive`. HarmonyOS `passive` is stored for client sync instead of invoking Huawei Push Kit. |
| `volume`        | integer   | no                                            | Critical notification volume, 0-10, default 5. |
| `badge`         | integer   | no                                            | App icon badge number. |
| `call`          | string    | no                                            | `1` repeats the ringtone for 30s. HarmonyOS maps it to `soundDuration=30` (requires `sound`); an explicit positive `soundDuration` wins. |
| `sound`         | string    | no                                            | Sound name. |
| `soundDuration` | integer   | no                                            | HarmonyOS ringtone duration in seconds, 1-60; requires `sound`. |
| `icon`          | string    | no                                            | Icon URL. |
| `image`         | string    | no                                            | Image URL. |
| `group`         | string    | no                                            | Notification group. |
| `isArchive`     | string    | no                                            | `1` archives; `0` skips archiving. |
| `ttl`           | integer   | no                                            | Archived-message lifetime in seconds. |
| `url`           | string    | no                                            | Click action URL. |
| `copy`          | string    | no                                            | Text copied by the copy action. |
| `platform`      | enum      | no                                            | `ios` or `harmony`. Omit to fan out to every bound platform. |
| `id`            | string/integer | no                                       | Notification identifier. Reuse overwrites the notification/history entry; numeric ids are required for later deletion and use the HarmonyOS range 0-2147483647. |
| `ciphertext`    | string    | no                                            | Base64 ciphertext for encrypted notifications. |
| `iv`            | string    | no                                            | Encryption initialization vector. |
| `action`        | enum      | no                                            | `alert` or `none`; used when `url` is absent. |
| `autoCopy`      | string    | no                                            | `1` lets the client automatically copy `copy`/`body` after sync. |
| `foregroundShow`| integer   | no                                            | HarmonyOS foreground display: `1` shows, `0` suppresses. |
| `inboxContent`  | string[]  | no                                            | HarmonyOS multi-line inbox-style content. |
| `data`          | string    | no                                            | HarmonyOS custom data payload. |

Unknown additional arguments remain pass-through custom fields for compatibility with the HTTP push API. Declared arguments are validated server-side against the schema, so wrong types, invalid `platform` values, fractional integer fields, and out-of-range values return tool errors before delivery.

The HTTP-only `device_keys` batch form is not exposed as an MCP tool. Agents that need multiple recipients should make separate `notify` calls (or the client may batch those calls itself).

### `delete_notification`

Deletes a notification previously sent with the same positive integer `id`.

| Argument     | Type    | Required      | Description |
| ------------ | ------- | ------------- | ----------- |
| `device_key` | string  | `/mcp` only   | Target device key. |
| `id`         | integer | yes           | Positive numeric id carried by the original notification. |
| `platform`   | enum    | no            | `ios` or `harmony`. Omit to request deletion on every bound platform. |

Deletion is intentionally separate from `notify` because it affects more than delivery:

- HarmonyOS receives a Huawei Push Kit `messages:revoke` request for the same `notifyId`;
- iOS receives the Bark silent deletion push for the same id;
- the server also removes the matching `extras.id` history entry for the `device_key` and records a deletion-sync event. This shared-history cleanup is not narrowed by `platform`;
- title, body, sound, and other notify fields are meaningless and are not part of this tool.

For backward compatibility, manually constructed `notify` calls may still carry the legacy `delete` flag because they share the HTTP push pipeline. That flag is deliberately not advertised in the `notify` schema; new clients should use `delete_notification`.

## Client configuration

Replace `<your-host>` and `<device_key>` before use. Keep the URL quoted in shell commands.

Cherry Studio:

```json
{
  "mcpServers": {
    "timelynotify": {
      "type": "streamableHttp",
      "url": "https://<your-host>/mcp/<device_key>"
    }
  }
}
```

VS Code:

```json
{
  "servers": {
    "timelynotify": {
      "type": "http",
      "url": "https://<your-host>/mcp/<device_key>"
    }
  }
}
```

Claude Code:

```sh
claude mcp add timelynotify --transport http "https://<your-host>/mcp/<device_key>"
```

or as JSON:

```json
{
  "mcpServers": {
    "timelynotify": {
      "type": "http",
      "url": "https://<your-host>/mcp/<device_key>"
    }
  }
}
```

Use the generic endpoint instead when the client should pass `device_key` as a tool argument:

```text
https://<your-host>/mcp
```

### Basic Auth

When the server is started with Basic Auth, every MCP request needs an `Authorization` header:

```text
Authorization: Basic <base64(user:password)>
```

For clients with a `headers` object, add for example:

```json
"headers": {
  "Authorization": "Basic <base64(user:password)>"
}
```

Claude Code example:

```sh
claude mcp add timelynotify --transport http "https://<your-host>/mcp/<device_key>" \
  --header "Authorization: Basic <base64(user:password)>"
```

Do not commit real credentials or base64-encoded credentials to a shared configuration file.

## Raw Streamable HTTP example

MCP clients normally perform this lifecycle automatically. For debugging with `curl`, initialize first, copy the returned `Mcp-Session-Id`, send `notifications/initialized`, then use `tools/list` and `tools/call` with that session header:

```sh
MCP_URL="http://127.0.0.1:18080/mcp/<device_key>"
HEADERS_FILE=$(mktemp)

# 1. initialize and capture response headers
curl -sS -D "$HEADERS_FILE" -o /dev/null -X POST "$MCP_URL" \
  -H 'Content-Type: application/json' \
  -H 'Accept: application/json, text/event-stream' \
  -d '{
    "jsonrpc": "2.0",
    "id": 1,
    "method": "initialize",
    "params": {
      "protocolVersion": "2025-11-25",
      "capabilities": {},
      "clientInfo": {"name": "curl", "version": "1.0"}
    }
  }'

SESSION_ID=$(sed -n 's/^Mcp-Session-Id: //p' "$HEADERS_FILE" | tr -d '\r' | tail -1)

# 2. complete the lifecycle
curl -sS -o /dev/null -w '%{http_code}\n' -X POST "$MCP_URL" \
  -H 'Content-Type: application/json' \
  -H 'Accept: application/json, text/event-stream' \
  -H "Mcp-Session-Id: $SESSION_ID" \
  -d '{"jsonrpc":"2.0","method":"notifications/initialized"}'

# 3. discover tools
curl -sS -X POST "$MCP_URL" \
  -H 'Content-Type: application/json' \
  -H 'Accept: application/json, text/event-stream' \
  -H "Mcp-Session-Id: $SESSION_ID" \
  -d '{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}'

# 4. send a notification
curl -sS -X POST "$MCP_URL" \
  -H 'Content-Type: application/json' \
  -H 'Accept: application/json, text/event-stream' \
  -H "Mcp-Session-Id: $SESSION_ID" \
  -d '{
    "jsonrpc": "2.0",
    "id": 3,
    "method": "tools/call",
    "params": {
      "name": "notify",
      "arguments": {
        "title": "MCP push",
        "body": "Hello from curl",
        "platform": "harmony",
        "id": 12345
      }
    }
  }'

# 5. delete that notification when needed
curl -sS -X POST "$MCP_URL" \
  -H 'Content-Type: application/json' \
  -H 'Accept: application/json, text/event-stream' \
  -H "Mcp-Session-Id: $SESSION_ID" \
  -d '{
    "jsonrpc": "2.0",
    "id": 4,
    "method": "tools/call",
    "params": {
      "name": "delete_notification",
      "arguments": {"id": 12345}
    }
  }'
```

When using `/mcp` rather than `/mcp/:device_key`, add `"device_key": "<device_key>"` to each tool call's `arguments`. When Basic Auth is enabled, add the `Authorization` header shown above to every curl request.

Successful `notify` text results are outcome-specific, for example `Notification delivered: iOS delivered`, `Notification accepted: HarmonyOS stored for sync (passive); iOS delivered`, or `Notification partially delivered: HarmonyOS failed; iOS delivered`. Successful deletion results similarly distinguish iOS deletion-signal delivery from HarmonyOS revoke acceptance.

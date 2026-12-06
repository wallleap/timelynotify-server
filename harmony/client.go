package harmony

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// sendAPIURL is the Huawei Push Kit downlink message sending endpoint.
// The project ID is interpolated at runtime since it is part of the
// credentials defined in harmony_certs.go.
//
// Use v3 per Huawei's "基于服务账号生成鉴权令牌" guide:
//
//	https://push-api.cloud.huawei.com/v3/[projectId]/messages:send
//
// V3 only supports HarmonyOS NEXT/5.x and later; V2 was for 3.x/4.x; V1 is
// the legacy form and is not recommended. This project targets HarmonyOS
// NEXT, so v3 is required.
const sendAPIURL = "https://push-api.cloud.huawei.com/v3/%s/messages:send"

// revokeAPIURL is the Huawei Push Kit message revocation endpoint (消息撤回).
// Unlike sendAPIURL it uses the v1 URL with the app-level Client ID (NOT the
// v3 project ID — the two ids belong to the same AGC project but differ):
//
//	https://push-api.cloud.huawei.com/v1/[clientId]/messages:revoke
//
// Auth is the same service-account JWT and the request still carries the
// "push-type: 0" (Alert) header; the body is a flat {notifyId, token[]}
// envelope (see revokeMessage). Revoke only reaches messages not yet
// delivered to the device or displayed but not yet clicked.
const revokeAPIURL = "https://push-api.cloud.huawei.com/v1/%s/messages:revoke"

// pushTypeHeader is the HTTP header name for the scenario message type.
// Per the V3 docs, the request MUST carry a "push-type" header; 0 = Alert
// (notification) message.
const (
	pushTypeHeader  = "push-type"
	pushTypeAlert   = "0"
	defaultCategory = "SUBSCRIPTION"
	defaultTTL      = 86400
	// maxSoundDuration is the V3 soundDuration upper bound in seconds.
	// Per Huawei docs the valid range is [1, 60]; the ringtone loops
	// until the duration elapses.
	maxSoundDuration = 60
)

// Message is the V3 scenario message request body.
//
// Per Huawei Push Kit V3 "推送场景化消息" / "发送通知消息" docs, the
// structure is:
//
//	{
//	  "payload": { "notification": {...} },
//	  "target":  { "token": ["..."] },
//	  "pushOptions": { "testMessage": false, "ttl": 86400 }
//	}
//
// The legacy V1/V2 shape ({message:{token,notification,data}}) is NOT
// accepted by the V3 endpoint and would silently drop messages.
type Message struct {
	Payload     Payload      `json:"payload"`
	Target      Target       `json:"target"`
	PushOptions *PushOptions `json:"pushOptions,omitempty"`
}

type Payload struct {
	Notification *Notification `json:"notification,omitempty"`
}

type Target struct {
	Token []string `json:"token"`
}

type PushOptions struct {
	TestMessage bool `json:"testMessage,omitempty"`
	TTL         int  `json:"ttl,omitempty"`
}

// Badge controls the app icon badge shown on the home screen.
// Per Huawei V3 docs addNum is the increment and setNum is the
// absolute value.  addNum is always at least 1; setNum is omitted
// when zero (via omitempty) so the server just increments the count.
type Badge struct {
	AddNum int  `json:"addNum,omitempty"`
	SetNum *int `json:"setNum,omitempty"`
}

type Notification struct {
	Category string `json:"category"` // e.g. "MARKETING"
	Title    string `json:"title"`
	Body     string `json:"body"`
	// Image is the URL of the large icon shown on the right side of the
	// notification.  Per Huawei docs it must be HTTPS and one of
	// PNG/JPG/JPEG/BMP (recommended <= 128x128 px).  Maps from Bark `icon`.
	Image          string       `json:"image,omitempty"`
	Badge          Badge        `json:"badge"`
	ClickAction    *ClickAction `json:"clickAction,omitempty"`
	ForegroundShow bool         `json:"foregroundShow"`
	// Sound is the custom notification ringtone file name resolved
	// against the app's /resources/rawfile directory (e.g. "alert.mp3").
	// Empty omits the field so the system default ringtone is used.
	// Ignored (silent) when category is MARKETING; the custom ringtone
	// right must also be granted in AGC.
	Sound string `json:"sound,omitempty"`
	// SoundDuration is the ringtone playback duration in seconds; only
	// effective together with Sound. Range [1, 60]: a shorter ringtone
	// loops until the duration elapses. Zero/omitted falls back to the
	// default 30s truncation.
	SoundDuration int `json:"soundDuration,omitempty"`
	// InboxContent is the V3 multi-line notification body. When non-empty
	// the notification renders as an inbox-style list (one row per entry)
	// and Style MUST be set to 3 — the client wires that pairing in Send.
	// See Huawei V3 "通知样式" docs.
	InboxContent []string `json:"inboxContent,omitempty"`
	// Style is the V3 notification display style. 0 = default (omitted),
	// 1 = big text, 2 = big picture, 3 = inbox. Send sets it to 3 when
	// InboxContent is non-empty; it stays 0 (omitted) otherwise.
	Style int `json:"style,omitempty"`
	// NotifyId is the V3 notification unique identifier (integer, range
	// [0, 2147483647]). Notifications sharing the same notifyId replace
	// each other; -1 or omitted lets Push Kit auto-generate one. Mapped
	// from the Bark `id` param (parsed to int; non-numeric values are
	// dropped). Zero is omitted (auto-generate) via omitempty.
	NotifyId int `json:"notifyId,omitempty"`
}

// ClickAction mirrors the V3 clickAction object. actionType 0 opens the
// app home, 1 opens an inner page (requires action or uri).
type ClickAction struct {
	ActionType int                    `json:"actionType"`
	Action     string                 `json:"action,omitempty"`
	URI        string                 `json:"uri,omitempty"`
	Data       map[string]interface{} `json:"data,omitempty"`
}

// revokeMessage is the v1 messages:revoke request body. Per Huawei's
// "消息撤回" docs the envelope is flat — unlike the nested v3 send shape:
//
//	{ "notifyId": 3114932, "token": ["pushToken1", "pushToken2"] }
//
// notifyId MUST equal the notifyId carried when the notification was
// originally sent (the Bark `id` param mapped to notification.notifyId);
// up to 1000 target tokens are allowed per call.
type revokeMessage struct {
	NotifyID int      `json:"notifyId"`
	Token    []string `json:"token"`
}

// Client is a minimal wrapper around the Huawei Push Kit HTTP API.
// It is safe for concurrent use and relies on TokenSource for auth.
type Client struct {
	ts      *TokenSource
	httpCli *http.Client
	baseURL string // Allows overriding the API endpoint (e.g. for testing)
}

// NewClient constructs a Client using the package-level projectID and
// a sensible HTTP timeout.
func NewClient(ts *TokenSource) *Client {
	return &Client{
		ts:      ts,
		httpCli: &http.Client{Timeout: 15 * time.Second},
	}
}

// NewClientWithURL is like NewClient but allows overriding the base URL.
// This is useful for local testing against a mock server.
func NewClientWithURL(ts *TokenSource, baseURL string) *Client {
	return &Client{
		ts:      ts,
		httpCli: &http.Client{Timeout: 15 * time.Second},
		baseURL: baseURL,
	}
}

// Send sends a push message to one or more target tokens.
//
// actionType: 0 = open app home on click, 1 = open inner page.
// data: optional JSON string placed under clickAction.data; if it is not
// valid JSON it is wrapped as {"data": <string>}. Pass "" to omit.
// icon: optional HTTPS URL for the notification large icon (maps to
// notification.image). Pass "" to omit.
// badgeNum: optional absolute badge value pointer controlling the V3
// badge object shape.  nil = default behaviour (sends addNum:1 to increment
// by one), non-nil = send setNum to the given value (including zero, which
// clears the badge).  addNum and setNum are NEVER both sent because V3
// semantics treat setNum as overriding addNum.
// sound: optional custom ringtone name mapped to notification.sound.
// A bare Bark sound name (shared with the iOS .caf sounds) gets ".mp3"
// appended for the HarmonyOS /resources/rawfile lookup; names already
// carrying an audio extension (.mp3/.wav/.mpeg) are kept as-is. Pass ""
// for the system default ringtone.
// soundDuration: ringtone playback duration in seconds, clamped to
// [1, 60]; only sent when sound is non-empty.
// foregroundShow: controls the V3 notification.foregroundShow field.
// 1 → true (display notifications while the app is in the foreground),
// any other value → false. The caller (route_push.go) is responsible
// for defaulting to 1 when the user does not pass the param.
// inboxContent: optional V3 notification.inboxContent multi-line body.
// When non-empty, Style is auto-set to 3 (inbox style) per the V3 docs;
// pass nil/empty to omit both fields.
// notifyId: optional V3 notification.notifyId (int, range [0, 2147483647]).
// Notifications with the same notifyId replace each other. Pass 0 to
// omit (let Push Kit auto-generate); the caller maps Bark `id` (string)
// to int — non-numeric values yield 0 (omitted).
//
// It returns the Huawei HTTP status code, the server's error code (if
// any), and an error (wrapped with context). On token-expired errors it
// invalidates the local cache and retries exactly once.
func (c *Client) Send(targetTokens []string, title, body, data, icon string, actionType int, badgeNum *int, sound string, soundDuration int, foregroundShow int, inboxContent []string, notifyId int) (httpStatus int, hmsCode int, err error) {
	if len(targetTokens) == 0 {
		return 0, 0, fmt.Errorf("no target tokens provided")
	}

	clickAction := &ClickAction{ActionType: actionType}
	if data != "" {
		clickAction.Data = parseDataField(data)
	}

	// Huawei V3 badge semantics: addNum and setNum are mutually exclusive.
	// When both are present setNum overrides addNum, so we send exactly one:
	//   - badgeNum == nil: addNum:1          (default: increment by 1)
	//   - badgeNum != nil: setNum=*badgeNum  (explicit absolute value, incl. 0)
	badge := Badge{}
	if badgeNum != nil {
		v := *badgeNum
		badge.SetNum = &v
	} else {
		badge.AddNum = 1
	}

	// Custom ringtone: normalize the Bark sound name to a rawfile file
	// name. soundDuration only takes effect alongside a sound, so drop it
	// (and clamp to [1, 60]) at the same boundary.
	sound = normalizeSoundName(sound)
	var soundDur int
	if sound != "" {
		soundDur = clampSoundDuration(soundDuration)
	}

	notification := &Notification{
		Category:       defaultCategory,
		Title:          title,
		Body:           body,
		Image:          icon,
		Badge:          badge,
		ClickAction:    clickAction,
		ForegroundShow: foregroundShow == 1,
		Sound:          sound,
		SoundDuration:  soundDur,
		NotifyId:       notifyId,
	}
	// V3 requires style=3 (inbox) whenever inboxContent is present;
	// omitting style silently degrades to the default single-line layout.
	if len(inboxContent) > 0 {
		notification.InboxContent = inboxContent
		notification.Style = 3
	}

	msg := &Message{
		Payload: Payload{
			Notification: notification,
		},
		Target: Target{Token: targetTokens},
		PushOptions: &PushOptions{
			TestMessage: false,
			TTL:         defaultTTL,
		},
	}

	enforceSnapshotBudget(msg)
	return c.sendWithRetry(msg)
}

// Revoke withdraws a previously delivered Alert (notification) message
// identified by notifyId from the given target tokens, via the v1
// messages:revoke endpoint. notifyId must be the same positive integer id
// carried by the original push (the Bark `id` param mapped to
// notification.notifyId); per Huawei's constraints only messages not yet
// delivered to the device, or displayed but not yet clicked, can be
// withdrawn — a push sent without an explicit notifyId cannot be revoked.
//
// Returns the Huawei HTTP status, business code and wrapped error. On the
// access-token-expired code (80200003) it invalidates the cached JWT and
// retries exactly once, mirroring Send.
func (c *Client) Revoke(targetTokens []string, notifyId int) (httpStatus int, hmsCode int, err error) {
	if len(targetTokens) == 0 {
		return 0, 0, fmt.Errorf("no target tokens provided")
	}
	if notifyId <= 0 {
		return 0, 0, fmt.Errorf("notifyId is required and must be positive for revoke")
	}

	msg := &revokeMessage{
		NotifyID: notifyId,
		Token:    targetTokens,
	}
	return c.withRetry(func() (int, int, error) { return c.doRevoke(msg) })
}

// parseDataField tries to parse data as a JSON object; on failure it wraps
// the raw string under a "data" key so custom data is never lost.
func parseDataField(data string) map[string]interface{} {
	var obj map[string]interface{}
	if err := json.Unmarshal([]byte(data), &obj); err == nil && obj != nil {
		return obj
	}
	return map[string]interface{}{"data": data}
}

// MergeClickActionData adds a Bark URL to the V3 clickAction data payload.
// Existing JSON-object data is preserved; non-JSON data remains available
// under the "data" key. A URL from the push request takes precedence over a
// pre-existing data.url value so notification clicks follow the request URL.
func MergeClickActionData(data, url string) string {
	if url == "" {
		return data
	}

	values := make(map[string]interface{})
	if data != "" {
		values = parseDataField(data)
	}
	if values == nil {
		values = make(map[string]interface{})
	}
	values["url"] = url

	encoded, err := json.Marshal(values)
	if err != nil {
		// values only comes from JSON-decoded data plus strings, so marshaling
		// should not fail. Preserve the original custom data defensively.
		return data
	}
	return string(encoded)
}

// MergeNoticeClickTarget adds the application-side action and an exact history
// locator. Message IDs are strings because Want parameters must not lose uint64
// precision in JavaScript. Reserved tn_* keys override untrusted custom data.
func MergeNoticeClickTarget(data, action, instanceID string, messageID uint64) string {
	values := make(map[string]interface{})
	if data != "" {
		values = parseDataField(data)
	}
	values["tn_action"] = action
	delete(values, "tn_instance_id")
	delete(values, "tn_message_id")
	if instanceID != "" && messageID != 0 {
		values["tn_instance_id"] = instanceID
		values["tn_message_id"] = strconv.FormatUint(messageID, 10)
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return data
	}
	return string(encoded)
}

// normalizeSoundName maps a Bark ringtone name to the HarmonyOS rawfile
// file name expected by the V3 notification.sound field. HarmonyOS
// resolves custom ringtones under the app's /resources/rawfile directory
// and requires the file extension (MP3/WAV/MPEG...). Bark sound names are
// shared across platforms but iOS uses .caf while the HarmonyOS client
// ships .mp3, so a bare name like "minuet" becomes "minuet.mp3"; a name
// already carrying an audio extension (case-insensitive) is kept as-is.
func normalizeSoundName(sound string) string {
	sound = strings.TrimSpace(sound)
	if sound == "" {
		return ""
	}
	// A .caf suffix is the iOS convention and never exists in the
	// HarmonyOS rawfile; strip it before deciding on the .mp3 suffix.
	if strings.HasSuffix(strings.ToLower(sound), ".caf") {
		sound = sound[:len(sound)-len(".caf")]
	}
	lower := strings.ToLower(sound)
	for _, ext := range []string{".mp3", ".wav", ".mpeg"} {
		if strings.HasSuffix(lower, ext) {
			return sound
		}
	}
	return sound + ".mp3"
}

// clampSoundDuration bounds the V3 soundDuration field to its documented
// range [1, 60] seconds. Non-positive values return 0 so the field is
// omitted (omitempty, default 30s truncation); values above 60 are capped.
func clampSoundDuration(seconds int) int {
	if seconds < 1 {
		return 0
	}
	if seconds > maxSoundDuration {
		return maxSoundDuration
	}
	return seconds
}

// withRetry runs fn once and retries exactly once when the first attempt
// fails with the "access token expired" business code (80200003), after
// invalidating the cached JWT. Both send (v3) and revoke (v1) share this
// recovery path.
func (c *Client) withRetry(fn func() (int, int, error)) (httpStatus int, hmsCode int, err error) {
	for attempt := 0; attempt < 2; attempt++ {
		httpStatus, hmsCode, err = fn()
		if err != nil {
			// If the error indicates an expired token, invalidate and retry.
			if hmsCode == 80200003 && attempt == 0 {
				c.ts.ForceInvalidate()
				continue
			}
			return httpStatus, hmsCode, err
		}
		return httpStatus, hmsCode, nil
	}
	return httpStatus, hmsCode, err
}

// sendWithRetry performs the v3 send call with one expired-token retry.
func (c *Client) sendWithRetry(msg *Message) (httpStatus int, hmsCode int, err error) {
	return c.withRetry(func() (int, int, error) { return c.doSend(msg) })
}

// doSend marshals the v3 send message and performs a single HTTP POST.
func (c *Client) doSend(msg *Message) (httpStatus int, hmsCode int, err error) {
	payload, err := json.Marshal(msg)
	if err != nil {
		return 0, 0, fmt.Errorf("marshal message: %w", err)
	}
	return c.postOnce(c.sendURL(), payload)
}

// doRevoke marshals the v1 revoke request and performs a single HTTP POST.
func (c *Client) doRevoke(msg *revokeMessage) (httpStatus int, hmsCode int, err error) {
	payload, err := json.Marshal(msg)
	if err != nil {
		return 0, 0, fmt.Errorf("marshal revoke message: %w", err)
	}
	apiURL, err := c.revokeURL()
	if err != nil {
		return 0, 0, err
	}
	return c.postOnce(apiURL, payload)
}

// sendURL returns the v3 messages:send endpoint, honoring the mock baseURL.
func (c *Client) sendURL() string {
	if c.baseURL != "" {
		return c.baseURL
	}
	return fmt.Sprintf(sendAPIURL, projectID)
}

// revokeURL returns the v1 messages:revoke endpoint, honoring the mock
// baseURL. The production URL requires the app-level clientID (distinct
// from the v3 projectID); an unset clientID is a configuration error the
// caller fixes by editing harmony_certs.go.
func (c *Client) revokeURL() (string, error) {
	if c.baseURL != "" {
		return c.baseURL, nil
	}
	if clientID == "" {
		return "", errors.New("harmony client ID not configured: set clientID in harmony/harmony_certs.go to revoke messages")
	}
	return fmt.Sprintf(revokeAPIURL, clientID), nil
}

// postOnce performs a single authenticated HTTP POST against a Huawei Push
// Kit endpoint and parses the common response envelope shared by the v3
// messages:send and v1 messages:revoke APIs. Both scenarios use the
// service-account JWT and the "push-type: 0" (Alert) header.
func (c *Client) postOnce(apiURL string, payload []byte) (httpStatus int, hmsCode int, err error) {
	// Get a valid JWT
	jwtToken, err := c.ts.Get()
	if err != nil {
		return 0, 0, fmt.Errorf("get auth token: %w", err)
	}

	req, err := http.NewRequest(http.MethodPost, apiURL, bytes.NewReader(payload))
	if err != nil {
		return 0, 0, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+jwtToken)
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	// The scenario message API requires the "push-type" header for both
	// send and revoke; 0 = Alert (notification) message.
	req.Header.Set(pushTypeHeader, pushTypeAlert)

	resp, err := c.httpCli.Do(req)
	if err != nil {
		return 0, 0, fmt.Errorf("http request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, 0, fmt.Errorf("read response: %w", err)
	}

	// Attempt to extract the Huawei-specific error code from the response.
	// Even if the HTTP status code is 200, the API may return a non-zero
	// business error code in the JSON body.
	var hmsResp hmsResponse
	jsonErr := json.Unmarshal(body, &hmsResp)
	var hmsRespCode int64
	if jsonErr == nil {
		hmsRespCode, _ = hmsResp.Code.Int64()
	}
	if jsonErr == nil {
		// Huawei returns code 80000000 for success (along with HTTP 200).
		// Non-zero codes other than 80000000 are actual errors.
		if hmsRespCode != 0 && hmsRespCode != 80000000 {
			return resp.StatusCode, int(hmsRespCode), fmt.Errorf("huawei push API error: status=%d code=%d message=%s", resp.StatusCode, hmsRespCode, hmsResp.Message)
		}
	} else if resp.StatusCode != http.StatusOK {
		// HTTP non-200 AND response body is not valid JSON — Huawei returned
		// a plain-text error (gateway timeouts, SSL errors, etc.). Mark this
		// distinctly so callers can tell "Huawei said code 80200001 invalid
		// token" from "Huawei returned a 502 with an HTML error page".
		return resp.StatusCode, 0, fmt.Errorf("huawei push API non-JSON error: status=%d body=%s", resp.StatusCode, string(body))
	} else {
		// HTTP 200 but body is not JSON — an edge case that shouldn't happen
		// in normal operation, but we still need to surface it rather than
		// silently pretending everything is fine (which is what the old code
		// did: hmsCode=0 with no error).
		return resp.StatusCode, 0, fmt.Errorf("huawei push API returned HTTP 200 but non-JSON body: %s", string(body))
	}

	// If HTTP status is 200 and no business error, it's a success.
	if resp.StatusCode == http.StatusOK {
		return resp.StatusCode, int(hmsRespCode), nil
	}

	return resp.StatusCode, 0, fmt.Errorf("huawei push API request failed: status=%d body=%s", resp.StatusCode, string(body))
}

// hmsResponse models the typical error response body returned by the
// Huawei Push Kit API.
type hmsResponse struct {
	Code    json.Number `json:"code"`
	Message string      `json:"msg"`
}

// ClickSnapshot carries a content preview inside clickAction data so the
// client can render the detail view instantly on notification click, before
// any local-database lookup or network sync completes. Exactly one flavor is
// used per message: plaintext (Title/Body, Markdown flagging the body format)
// for ordinary pushes, or the opaque Ciphertext/IV pair for end-to-end
// encrypted pushes — the ciphertext is safe to expose because client-side
// keys never leave the device, and it lets the app decrypt locally without
// a network round trip.
type ClickSnapshot struct {
	Title      string
	Body       string
	Markdown   bool
	Ciphertext string
	IV         string
}

// Reserved snapshot keys inside clickAction data. They are always stripped
// from untrusted custom data first so a sender cannot forge routing or
// snapshot metadata (consistent with MergeNoticeClickTarget's tn_* hygiene).
var snapshotKeys = []string{"tn_title", "tn_body", "tn_md", "tn_ct", "tn_iv"}

// MergeClickSnapshot merges a content snapshot into the clickAction data
// JSON. Reserved tn_* snapshot keys in existing custom data are always
// dropped, even when snapshot is nil, so forged previews never reach the
// client. A nil or empty snapshot leaves only the hygiene cleanup.
func MergeClickSnapshot(data string, snapshot *ClickSnapshot) string {
	values := make(map[string]interface{})
	if data != "" {
		values = parseDataField(data)
	}
	for _, key := range snapshotKeys {
		delete(values, key)
	}
	if snapshot != nil {
		if snapshot.Ciphertext != "" {
			values["tn_ct"] = snapshot.Ciphertext
			if snapshot.IV != "" {
				values["tn_iv"] = snapshot.IV
			}
		} else if snapshot.Title != "" || snapshot.Body != "" {
			if snapshot.Title != "" {
				values["tn_title"] = snapshot.Title
			}
			if snapshot.Body != "" {
				values["tn_body"] = snapshot.Body
				if snapshot.Markdown {
					values["tn_md"] = "1"
				}
			}
		}
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return data
	}
	return string(encoded)
}

// pushPayloadBudget is Huawei's documented upper bound for one downlink
// message body, push tokens excluded. Everything else — notification title,
// body, inbox lines, image URL and clickAction data — shares this budget,
// so a duplicated snapshot copy must yield when space runs out.
const pushPayloadBudget = 4096

// envelopeReserve covers the target/payload/pushOptions JSON scaffolding
// that payloadSize does not measure (tokens themselves are excluded per
// Huawei's documentation but the structural keys are not free).
const envelopeReserve = 128

// minSnapshotBody is the smallest plaintext preview worth keeping; anything
// shorter is dropped in favor of the classic lookup path.
const minSnapshotBody = 64

// payloadSize measures the marshaled payload and pushOptions, the parts of
// the message that count against pushPayloadBudget (tokens excluded).
func payloadSize(msg *Message) int {
	total := envelopeReserve
	if p, err := json.Marshal(msg.Payload); err == nil {
		total += len(p)
	}
	if msg.PushOptions != nil {
		if o, err := json.Marshal(msg.PushOptions); err == nil {
			total += len(o)
		}
	}
	return total
}

// snapshotData returns the clickAction data map when it carries any snapshot
// key, or nil when there is nothing to trim.
func snapshotData(msg *Message) map[string]interface{} {
	n := msg.Payload.Notification
	if n == nil || n.ClickAction == nil || n.ClickAction.Data == nil {
		return nil
	}
	for _, key := range snapshotKeys {
		if _, ok := n.ClickAction.Data[key]; ok {
			return n.ClickAction.Data
		}
	}
	return nil
}

// truncateUTF8Bytes cuts s to at most n bytes without splitting a multi-byte
// rune; the trailing partial rune is dropped.
func truncateUTF8Bytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.ValidString(s[:n]) {
		n--
	}
	return s[:n]
}

// enforceSnapshotBudget keeps the marshaled message within Huawei's 4KB
// budget by shrinking snapshot copies, which duplicate content already
// carried by the notification itself. The ciphertext snapshot is opaque and
// all-or-nothing: a truncated ciphertext can never decrypt, so it is dropped
// as a whole. The plaintext body preview degrades gracefully — it only
// bridges the seconds before the local database lookup completes — so it is
// truncated to fit, and dropped entirely when even a minimal preview no
// longer fits. Custom data keys and routing metadata are never touched.
func enforceSnapshotBudget(msg *Message) {
	data := snapshotData(msg)
	if data == nil {
		return
	}
	if payloadSize(msg) <= pushPayloadBudget {
		return
	}
	// Ciphertext first: it cannot be truncated, and it is usually the largest
	// snapshot member. Plaintext snapshots do not coexist with it, so this
	// either fixes encrypted pushes or is a no-op for plaintext ones.
	if _, ok := data["tn_ct"]; ok {
		delete(data, "tn_ct")
		delete(data, "tn_iv")
		return
	}
	// Plaintext: shave tn_body iteratively. Escaping makes the encoded length
	// imprecise (e.g. multi-byte runes and <沧\u003e sequences), so re-measure
	// after each cut instead of computing a single exact truncation.
	for i := 0; i < 6; i++ {
		size := payloadSize(msg)
		if size <= pushPayloadBudget {
			return
		}
		body, ok := data["tn_body"].(string)
		if !ok {
			break
		}
		excess := size - pushPayloadBudget
		newLen := len(body) - excess - 16
		if newLen < minSnapshotBody {
			break
		}
		data["tn_body"] = truncateUTF8Bytes(body, newLen)
	}
	if payloadSize(msg) > pushPayloadBudget {
		for _, key := range snapshotKeys {
			delete(data, key)
		}
	}
}

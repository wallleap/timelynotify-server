package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/gofiber/fiber/v2/utils"
	jsoniter "github.com/json-iterator/go"
	"github.com/mritd/logger"

	"github.com/wallleap/timelynotify-server/apns"
	"github.com/wallleap/timelynotify-server/database"
	"github.com/wallleap/timelynotify-server/harmony"
	"github.com/wallleap/timelynotify-server/internal/logging"
	"github.com/wallleap/timelynotify-server/internal/markdowntext"
	"github.com/wallleap/timelynotify-server/internal/pushpolicy"
	"github.com/wallleap/timelynotify-server/internal/pushresult"

	"github.com/gofiber/fiber/v2"
)

const DEFAULT_TITLE = "订阅通知"

// Maximum number of batch pushes allowed, -1 means no limit
var maxBatchPushCount = -1

// wellKnownProbeKeys are path segments commonly probed by internet scanners
// (GET /favicon.ico, /robots.txt, /sse, /api/*, ...). They fall through to
// the /:device_key push catch-all and would otherwise log a noisy ERROR per
// probe. An unregistered probe key gets a quiet 404 instead; a key that IS
// registered (custom keys are honored at registration) still pushes normally.
var wellKnownProbeKeys = map[string]struct{}{
	".env":        {},
	".git":        {},
	"api":         {},
	"events":      {},
	"favicon.ico": {},
	"robots.txt":  {},
	"sitemap.xml": {},
	"sse":         {},
	"stream":      {},
}

// pushAPNs is the seam used by push() to deliver to APNs. Tests override it to
// run the push pipeline offline; production keeps the real APNs client.
var pushAPNs = func(msg *apns.PushMessage) (int, error) { return apns.Push(msg) }

// harmonyClient is initialized at startup if HarmonyOS credentials are valid.
var harmonyClient *harmony.Client
var harmonyInitOnce sync.Once

func initHarmony() {
	harmonyInitOnce.Do(func() {
		ts, err := harmony.NewTokenSource()
		if err != nil {
			logger.Warnf("HarmonyOS push client not initialized: %v", err)
			return
		}

		// Check for mock URL in environment
		mockURL := os.Getenv("BARK_SERVER_HARMONY_MOCK_URL")
		if mockURL != "" {
			logger.Infof("HarmonyOS push client using mock URL: %s", mockURL)
			harmonyClient = harmony.NewClientWithURL(ts, mockURL)
		} else {
			harmonyClient = harmony.NewClient(ts)
		}

		logger.Info("HarmonyOS push client initialized")
	})
}

var pushHarmony = func(targetTokens []string, title, body, data, icon string, actionType int, setNum *int, sound string, soundDuration int, foregroundShow int, inboxContent []string, notifyId int) (int, int, error) {
	if harmonyClient == nil {
		return 0, 0, fmt.Errorf("harmony client not initialized")
	}
	return harmonyClient.Send(targetTokens, title, body, data, icon, actionType, setNum, sound, soundDuration, foregroundShow, inboxContent, notifyId)
}

// revokeHarmony is the seam used by pushRevoke() to withdraw a HarmonyOS
// notification. Tests override it to run the pipeline offline.
var revokeHarmony = func(targetTokens []string, notifyId int) (int, int, error) {
	if harmonyClient == nil {
		return 0, 0, fmt.Errorf("harmony client not initialized")
	}
	return harmonyClient.Revoke(targetTokens, notifyId)
}

func init() {
	// V2 API
	registerRouteWithWeight("push", 50, func(router fiber.Router) {
		router.Post("/push", rateLimitPushMiddleware, func(c *fiber.Ctx) error { return routeDoPush(c) })
	})

	// compatible with old requests
	registerRouteWithWeight("push_compat", 1, func(router fiber.Router) {
		router.Get("/:device_key", rateLimitPushMiddleware, func(c *fiber.Ctx) error { return routeDoPush(c) })
		router.Post("/:device_key", rateLimitPushMiddleware, func(c *fiber.Ctx) error { return routeDoPush(c) })

		router.Get("/:device_key/:body", rateLimitPushMiddleware, func(c *fiber.Ctx) error { return routeDoPush(c) })
		router.Post("/:device_key/:body", rateLimitPushMiddleware, func(c *fiber.Ctx) error { return routeDoPush(c) })

		router.Get("/:device_key/:title/:body", rateLimitPushMiddleware, func(c *fiber.Ctx) error { return routeDoPush(c) })
		router.Post("/:device_key/:title/:body", rateLimitPushMiddleware, func(c *fiber.Ctx) error { return routeDoPush(c) })

		router.Get("/:device_key/:title/:subtitle/:body", rateLimitPushMiddleware, func(c *fiber.Ctx) error { return routeDoPush(c) })
		router.Post("/:device_key/:title/:subtitle/:body", rateLimitPushMiddleware, func(c *fiber.Ctx) error { return routeDoPush(c) })
	})
}

// Set the maximum number of batch pushes allowed
func SetMaxBatchPushCount(count int) {
	maxBatchPushCount = count
}

// logPushFailure logs a push failure. 404 (device not found, e.g. scanner
// probes) is a client-side condition logged at INFO; everything else is a
// server-side fault logged at ERROR.
// rid is the request trace id (may be empty when invoked outside an HTTP
// request, e.g. in tests). deviceKey is middle-masked before writing.
func logPushFailure(rid, stage, deviceKey string, code int, err error) {
	maskedKey := logging.MaskMiddle(deviceKey)
	if code == 404 {
		logger.Infof("[Push] rid=%s %s not found: device_key=%s code=%d err=%v", rid, stage, maskedKey, code, err)
		return
	}
	logger.Errorf("[Push] rid=%s %s failed: device_key=%s code=%d err=%v", rid, stage, maskedKey, code, err)
}

func routeDoPush(c *fiber.Ctx) error {
	rid := ridFrom(c)
	contentType := utils.ToLower(utils.UnsafeString(c.Request().Header.ContentType()))
	contentType = utils.ParseVendorSpecificContentType(contentType)

	logger.Infof("[Push] rid=%s received: method=%s path=%s content-type=%s",
		rid, c.Method(), c.Path(), contentType)

	if strings.HasPrefix(contentType, "application/json") {
		return routeDoPushV2(c, rid)
	}
	return routeDoPushV1(c, rid)
}

func routeDoPushV1(c *fiber.Ctx, rid string) error {
	logger.Infof("[Push] rid=%s V1 request: path=%s", rid, c.Path())

	params := make(map[string]interface{})
	visitor := func(key, value []byte) {
		params[strings.ToLower(string(key))] = string(value)
	}
	c.Request().URI().QueryArgs().VisitAll(visitor)
	c.Request().PostArgs().VisitAll(visitor)
	form, err := c.Request().MultipartForm()
	if err == nil {
		for key, val := range form.Value {
			if len(val) > 0 {
				params[key] = val[0]
			}
		}
	}
	pathParams, err := extractUrlPathParams(c)
	if err != nil {
		logger.Warnf("[Push] rid=%s V1 path parse failed: %v", rid, err)
		return c.Status(400).JSON(failed(400, "url path parse failed: %v", err))
	}
	for key, val := range pathParams {
		params[key] = val
	}

	deviceKey := ""
	if dk, ok := params["device_key"]; ok {
		deviceKey = fmt.Sprint(dk)
	}
	// Log params with sensitive/content fields masked so operators can see
	// what was submitted without leaking tokens or message body.
	if bodyBytes, mErr := jsoniter.Marshal(logging.MaskSensitiveFields(params)); mErr == nil {
		logger.Infof("[Push] rid=%s V1 params: %s", rid, string(bodyBytes))
	}

	code, err := push(rid, params)
	if err != nil {
		logPushFailure(rid, "V1", deviceKey, code, err)
		return c.Status(code).JSON(failed(code, "%s", err.Error()))
	}
	logger.Infof("[Push] rid=%s V1 success: device_key=%s code=%d", rid, logging.MaskMiddle(deviceKey), code)
	return c.JSON(success())
}

func routeDoPushV2(c *fiber.Ctx, rid string) error {
	logger.Infof("[Push] rid=%s V2 request: path=%s", rid, c.Path())

	params := make(map[string]interface{})
	if err := c.BodyParser(&params); err != nil && err != fiber.ErrUnprocessableEntity {
		logger.Warnf("[Push] rid=%s V2 body parse failed: %v", rid, err)
		return c.Status(400).JSON(failed(400, "request bind failed: %v", err))
	}
	c.Request().URI().QueryArgs().VisitAll(func(key, value []byte) {
		params[strings.ToLower(string(key))] = string(value)
	})
	pathParams, err := extractUrlPathParams(c)
	if err != nil {
		logger.Warnf("[Push] rid=%s V2 path parse failed: %v", rid, err)
		return c.Status(400).JSON(failed(400, "url path parse failed: %v", err))
	}
	for key, val := range pathParams {
		params[key] = val
	}

	var deviceKeys []string
	if keys, ok := params["device_keys"]; ok {
		switch keys := keys.(type) {
		case string:
			deviceKeys = strings.Split(keys, ",")
		case []interface{}:
			for _, key := range keys {
				deviceKeys = append(deviceKeys, fmt.Sprint(key))
			}
		default:
			return c.Status(400).JSON(failed(400, "invalid type for device_keys"))
		}
		delete(params, "device_keys")
	}

	count := len(deviceKeys)

	if count == 0 {
		deviceKey := ""
		if dk, ok := params["device_key"]; ok {
			deviceKey = fmt.Sprint(dk)
		}
		if bodyBytes, mErr := jsoniter.Marshal(logging.MaskSensitiveFields(params)); mErr == nil {
			logger.Infof("[Push] rid=%s V2 single params: %s", rid, string(bodyBytes))
		}
		code, err := push(rid, params)
		if err != nil {
			logPushFailure(rid, "V2", deviceKey, code, err)
			return c.Status(code).JSON(failed(code, "%s", err.Error()))
		}
		logger.Infof("[Push] rid=%s V2 single success: device_key=%s code=%d", rid, logging.MaskMiddle(deviceKey), code)
		return c.JSON(success())
	}

	logger.Infof("[Push] rid=%s V2 batch push: count=%d", rid, count)
	if count > maxBatchPushCount && maxBatchPushCount != -1 {
		logger.Warnf("[Push] rid=%s V2 batch exceeds limit: count=%d limit=%d", rid, count, maxBatchPushCount)
		return c.Status(400).JSON(failed(400, "batch push count exceeds the maximum limit: %d", maxBatchPushCount))
	}

	var wg sync.WaitGroup
	result := make([]map[string]interface{}, count)
	var mu sync.Mutex

	for i := 0; i < count; i++ {
		newParams := make(map[string]interface{})
		for k, v := range params {
			newParams[k] = v
		}
		newParams["device_key"] = deviceKeys[i]

		wg.Add(1)
		go func(i int, newParams map[string]interface{}) {
			defer wg.Done()

			// Captures rid and deviceKeys[i] for consistent logging even
			// though newParams["device_key"] already holds the key — we
			// still mask it the same way.
			code, err := push(rid, newParams)

			mu.Lock()
			result[i] = make(map[string]interface{})
			if err != nil {
				result[i]["message"] = err.Error()
				logPushFailure(rid, "V2 batch item", deviceKeys[i], code, err)
			} else {
				logger.Infof("[Push] rid=%s V2 batch item success: device_key=%s code=%d",
					rid, logging.MaskMiddle(deviceKeys[i]), code)
			}
			result[i]["code"] = code
			result[i]["device_key"] = deviceKeys[i]
			mu.Unlock()
		}(i, newParams)
	}
	wg.Wait()
	logger.Infof("[Push] rid=%s V2 batch completed: total=%d", rid, count)
	return c.JSON(data(result))
}

func extractUrlPathParams(c *fiber.Ctx) (map[string]interface{}, error) {
	// parse url path (highest priority)
	params := make(map[string]interface{})
	if pathDeviceKey := c.Params("device_key"); pathDeviceKey != "" {
		params["device_key"] = pathDeviceKey
	}
	if subtitle := c.Params("subtitle"); subtitle != "" {
		str, err := url.QueryUnescape(subtitle)
		if err != nil {
			return nil, err
		}
		params["subtitle"] = str
	}
	if title := c.Params("title"); title != "" {
		str, err := url.QueryUnescape(title)
		if err != nil {
			return nil, err
		}
		params["title"] = str
	}
	if body := c.Params("body"); body != "" {
		str, err := url.QueryUnescape(body)
		if err != nil {
			return nil, err
		}
		params["body"] = str
	}
	return params, nil
}

// toInt coerces a string to int with STRICT integer parsing. Used for
// numeric query params and normalized JSON numbers (see numberToString).
// strconv.Atoi rejects partial/non-integer input ("2.147e+09", "12abc")
// outright — the previous fmt.Sscanf("%d") implementation silently
// consumed the leading digits of a scientific-notation string and
// returned no error (e.g. "2.147483647e+09" parsed as 2).
func toInt(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("parse int %q: %w", s, err)
	}
	return n, nil
}

// numberToString renders a request parameter value as a plain, integer
// string. JSON numbers decode as float64, and fmt.Sprint renders large
// ones in scientific notation (float64(2147483647) →
// "2.147483647e+09"), which then breaks id/notifyId/badge parsing.
// Integral float64 values render via int64 (no exponent); non-integral
// values use fixed-point notation; strings and json.Number pass through.
// All integer ids in this codebase stay well within float64 exactness
// (HMS notifyId max is 2^31-1 ≪ 2^53).
func numberToString(v interface{}) string {
	switch n := v.(type) {
	case nil:
		return ""
	case string:
		return n
	case json.Number:
		return n.String()
	case float64:
		if n == float64(int64(n)) {
			return strconv.FormatInt(int64(n), 10)
		}
		return strconv.FormatFloat(n, 'f', -1, 64)
	case int:
		return strconv.Itoa(n)
	case int64:
		return strconv.FormatInt(n, 10)
	default:
		return fmt.Sprint(v)
	}
}

// isTruthyFlag parses a boolean-ish request parameter across the shapes
// the V1 (query/form strings) and V2 (JSON bool/number) entry points
// produce: bools pass through; numbers are truthy when non-zero; strings
// accept "1"/"true"/"yes"/"on" (case-insensitive, whitespace trimmed); an
// empty string means bare flag presence (?revoke) and is truthy; anything
// else (e.g. "0"/"false"/"no") is false.
func isTruthyFlag(v interface{}) bool {
	switch val := v.(type) {
	case bool:
		return val
	case nil:
		return false
	case string:
		switch strings.ToLower(strings.TrimSpace(val)) {
		case "":
			return true
		case "1", "true", "yes", "on":
			return true
		default:
			return false
		}
	default:
		// JSON numbers (float64/int) arrive here; non-zero is truthy.
		if n, err := toInt(numberToString(v)); err == nil {
			return n != 0
		}
		return true
	}
}

// lookupExtrasFold returns the first value whose key matches name
// case-insensitively. Most V1 query/form keys are lowercased by push(), but
// V2 JSON object keys keep their original casing.
func lookupExtrasFold(values map[string]interface{}, name string) (interface{}, bool) {
	for key, value := range values {
		if strings.EqualFold(key, name) {
			return value, true
		}
	}
	return nil, false
}

// toInboxStrings coerces a V2 JSON array ([]interface{}), a V1 JSON-encoded
// string (`'["a","b"]'`), or a plain V1 string into the []string form the
// HarmonyOS V3 client expects for notification.inboxContent. Empty arrays and
// empty strings yield nil so the field is omitted entirely.
func toInboxStrings(v interface{}) []string {
	switch val := v.(type) {
	case []string:
		out := make([]string, 0, len(val))
		for _, s := range val {
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	case []interface{}:
		out := make([]string, 0, len(val))
		for _, item := range val {
			s := fmt.Sprint(item)
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		// V1 query/form carries a single string; try JSON array first so
		// `?inboxContent=["a","b"]` works, then fall back to a single-line
		// array for bare strings.
		var arr []string
		if err := jsoniter.Unmarshal([]byte(val), &arr); err == nil {
			out := make([]string, 0, len(arr))
			for _, s := range arr {
				if s != "" {
					out = append(out, s)
				}
			}
			return out
		}
		var raw []interface{}
		if err := jsoniter.Unmarshal([]byte(val), &raw); err == nil {
			out := make([]string, 0, len(raw))
			for _, item := range raw {
				s := fmt.Sprint(item)
				if s != "" {
					out = append(out, s)
				}
			}
			return out
		}
		if val != "" {
			return []string{val}
		}
		return nil
	default:
		s := fmt.Sprint(val)
		if s != "" {
			return []string{s}
		}
		return nil
	}
}

// push dispatches a single logical push request to one or more devices.
// rid is the request trace id threaded through every business log so a
// multi-platform fan-out can be correlated back to one HTTP request.
func push(rid string, params map[string]interface{}) (int, error) {
	code, _, err := pushWithOutcome(rid, params)
	return code, err
}

// pushWithOutcome is the shared delivery core used by HTTP and MCP. It keeps
// the HTTP response contract unchanged while exposing per-platform outcomes
// to callers that can display them accurately.
func pushWithOutcome(rid string, params map[string]interface{}) (int, *pushresult.Outcome, error) {
	outcome := &pushresult.Outcome{}
	msg := apns.PushMessage{
		Body:      "",
		Sound:     "1107",
		ExtParams: make(map[string]interface{}),
	}

	for key, val := range params {
		switch val := val.(type) {
		case string:
			switch strings.ToLower(string(key)) {
			case "id":
				msg.Id = val
				msg.ExtParams["id"] = val
			case "device_key":
				msg.DeviceKey = val
			case "subtitle":
				msg.Subtitle = val
			case "title":
				msg.Title = val
			case "body":
				msg.Body = val
			case "sound":
				// Keep the raw name for HarmonyOS: the V3 client appends
				// ".mp3" for the app /resources/rawfile lookup, while APNs
				// uses the .caf-suffixed msg.Sound below.
				msg.ExtParams["sound"] = val
				if strings.HasSuffix(val, ".caf") {
					msg.Sound = val
				} else {
					msg.Sound = val + ".caf"
				}
			case "soundduration":
				if n, err := toInt(val); err == nil {
					msg.ExtParams["soundduration"] = n
				}
			case "foregroundshow":
				// HarmonyOS V3 foregroundShow: "1" displays notifications while
				// the app is in the foreground; any other value (including
				// "0"/"false"/non-numeric) suppresses foreground display.
				// Store the raw string here; the normalization block below
				// converts it (and JSON numeric variants) to int.
				msg.ExtParams["foregroundShow"] = val
			case "badge":
				if n, err := toInt(val); err == nil {
					msg.Badge = n
					msg.HasBadge = true
				}
			case "platform":
				msg.ExtParams["_platform"] = val
			case "icon":
				// Users often copy example URLs wrapped in backticks/whitespace
				// from docs; APNs image loading and Huawei image download both
				// fail silently on such URLs, so trim once here for both.
				msg.ExtParams["icon"] = strings.TrimSpace(strings.Trim(val, "`"))
			default:
				msg.ExtParams[strings.ToLower(string(key))] = val
			}
		case map[string]interface{}:
			for k, v := range val {
				msg.ExtParams[k] = v
			}
		default:
			msg.ExtParams[key] = val
		}
	}

	// Numeric badge handling for JSON numeric types (float64/int) that bypassed
	// the string case above; clean up the ExtParams side-effect too.  Any int
	// value is accepted (including zero and negatives), HasBadge distinguishes
	// "not set" from an explicit zero.
	if v, ok := msg.ExtParams["badge"]; ok && !msg.HasBadge {
		if n, err := toInt(numberToString(v)); err == nil {
			msg.Badge = n
			msg.HasBadge = true
		}
		delete(msg.ExtParams, "badge")
	}
	// id normalization: V2 JSON numeric ids arrive as float64 and bypass the
	// string case above (which sets msg.Id). Convert any type to string so
	// HarmonyOS notifyId parsing (toInt(msg.Id)) and APNs collapse-id both
	// work; also normalize the ExtParams value to string for consistent
	// downstream matching (gotify overwrite uses fmt.Sprint on extras["id"]).
	// numberToString (NOT fmt.Sprint) keeps large integers intact instead
	// of rendering them in scientific notation.
	if v, ok := msg.ExtParams["id"]; ok {
		s := numberToString(v)
		if msg.Id == "" {
			msg.Id = s
		}
		msg.ExtParams["id"] = s
	}
	// Numeric soundDuration for JSON numeric types (float64/int) bypassed
	// the string switch above, and JSON keys keep their original casing
	// there (e.g. "soundDuration"). Normalize to int under the lowercase
	// key; unparseable values are dropped. The HarmonyOS V3 client later
	// clamps to [1, 60]. Query (lowercase, parsed as string) wins over
	// body on conflict, matching the Bark precedence rules.
	for _, k := range []string{"soundDuration", "soundduration"} {
		if v, ok := msg.ExtParams[k]; ok {
			delete(msg.ExtParams, k)
			if n, err := toInt(numberToString(v)); err == nil {
				msg.ExtParams["soundduration"] = n
			}
		}
	}
	// Numeric foregroundShow for JSON numeric types (float64/int) bypassed
	// the string switch above, and JSON keys keep their original casing
	// there (e.g. "foregroundShow"). Normalize to int under the canonical
	// key; non-numeric values map to 0 (false). V3 semantics: 1 → true,
	// any other value → false. pushToHarmony defaults to 1 when absent.
	for _, k := range []string{"foregroundShow", "foregroundshow"} {
		if v, ok := msg.ExtParams[k]; ok {
			delete(msg.ExtParams, k)
			if n, err := toInt(numberToString(v)); err == nil {
				msg.ExtParams["foregroundShow"] = n
			} else {
				msg.ExtParams["foregroundShow"] = 0
			}
		}
	}
	// InboxContent normalization: V2 JSON arrays arrive as []interface{}
	// under the original-cased key; V1 string values may be JSON arrays or
	// plain strings under the lowercase key. Convert to []string under the
	// canonical lowercase key; empty arrays are dropped so the V3 client
	// omits both inboxContent and style. HarmonyOS-only field (APNs just
	// ignores it in the custom payload).
	for _, k := range []string{"inboxContent", "inboxcontent"} {
		if v, ok := msg.ExtParams[k]; ok {
			delete(msg.ExtParams, k)
			if s := toInboxStrings(v); len(s) > 0 {
				msg.ExtParams["inboxcontent"] = s
				// inboxContent is the multi-line rendering of the same text.
				// When no body is supplied, derive the plain body from it so
				// the history record, the V3 `body` field and other platforms
				// do not fall back to "Empty Message". An explicit body always
				// wins; the original array is still forwarded separately.
				if msg.Body == "" {
					msg.Body = strings.Join(s, "\n")
				}
			}
		}
	}
	// Delete flag normalization: V1 query/form values land under the
	// lowercase "delete" key (handled in the string switch above); V2 JSON
	// keeps the original casing and may use a bool, number or string.
	// Collapse any casing into the canonical "delete" key holding "1" when
	// truthy, and drop the raw key otherwise, so the APNs custom payload
	// only ever carries the literal "1" the Bark app matches on, and
	// IsDelete() sees a consistent value for the short-circuit below.
	for k, v := range msg.ExtParams {
		if strings.ToLower(k) != "delete" {
			continue
		}
		delete(msg.ExtParams, k)
		if isTruthyFlag(v) {
			msg.ExtParams["delete"] = "1"
		}
	}
	if msg.DeviceKey == "" {
		logger.Errorf("[Push] rid=%s device key is empty", rid)
		return 400, outcome, fmt.Errorf("device key is empty")
	}

	// Bark-compatible `delete` withdrawal: a truthy flag reroutes the whole
	// request into pushDelete() — HarmonyOS targets go through the Huawei
	// v1 messages:revoke API, iOS targets receive the standard Bark silent
	// push so the Bark app removes the notification. Only device_key + id
	// (the original notifyId / Bark id) are meaningful; every other push
	// parameter is ignored by design and nothing is published to the
	// monitoring stream since no notification is delivered.
	if msg.IsDelete() {
		return pushDeleteWithOutcome(rid, &msg)
	}

	if msg.IsEmptyAlert() {
		msg.Body = "Empty Message"
	}

	maskedKey := logging.MaskMiddle(msg.DeviceKey)
	logger.Infof("[Push] rid=%s device lookup: device_key=%s", rid, maskedKey)
	devices, err := db.DevicesByKey(msg.DeviceKey)
	if err != nil {
		// Scanner probes land here with well-known names; fail quietly with
		// 404 instead of the noisy 400 client-error path.
		if _, probe := wellKnownProbeKeys[msg.DeviceKey]; probe {
			logger.Infof("[Push] rid=%s probe path rejected: device_key=%s", rid, maskedKey)
			return 404, outcome, fmt.Errorf("device not found")
		}
		logger.Errorf("[Push] rid=%s device not found: device_key=%s err=%v", rid, maskedKey, err)
		return 400, outcome, fmt.Errorf("failed to get device info: %v", err)
	}

	// Explicit `platform` param narrows delivery to one platform; without it
	// we fan out to every (key, platform) record so a single device_key can
	// reach both iOS and HarmonyOS devices at once.
	explicitPlatform, _ := msg.ExtParams["_platform"].(string)
	targets := make([]*database.DeviceInfo, 0, len(devices))
	for _, di := range devices {
		if di.Token == "" {
			// Skip records whose token was cleared (e.g. after a prior
			// BadDeviceToken). The record stays so the key remains known,
			// but we don't push to a dead token.
			continue
		}
		if explicitPlatform != "" && di.Platform != explicitPlatform {
			continue
		}
		targets = append(targets, di)
	}
	if len(targets) == 0 {
		logger.Warnf("[Push] rid=%s no valid target: device_key=%s explicit=%s", rid, maskedKey, explicitPlatform)
		return 400, outcome, fmt.Errorf("no valid device token for key %s", msg.DeviceKey)
	}
	if explicitPlatform != "" {
		logger.Infof("[Push] rid=%s platform override: device_key=%s explicit=%s targets=%d",
			rid, maskedKey, explicitPlatform, len(targets))
	} else {
		logger.Infof("[Push] rid=%s platform resolved: device_key=%s targets=%d", rid, maskedKey, len(targets))
	}

	// Record the push once per logical request. A no-archive encrypted Harmony
	// message is retained only long enough for the client to fetch and decrypt it.
	hasHarmonyTarget := false
	for _, target := range targets {
		if target.Platform == "harmony" {
			hasHarmonyTarget = true
			break
		}
	}
	harmonyPassive := hasHarmonyTarget && pushpolicy.HarmonyPassive(msg.ExtParams)
	var historyErr error
	var historyID uint64
	if pushpolicy.ShouldPublishHistory(msg.ExtParams, hasHarmonyTarget) {
		historyID, historyErr = gotifyPublishWithID(&msg)
		if historyErr != nil {
			logger.Errorf("[Push] rid=%s history publish failed: device_key=%s err=%v", rid, maskedKey, historyErr)
		}
	}
	// Harmony passive is delivered through the history sync queue instead of
	// Huawei V3. A failed write is a failed Harmony delivery, while an iOS
	// target (if any) still follows the normal APNs fan-out semantics.
	deliver := func(di *database.DeviceInfo) (int, error) {
		if di.Platform == "harmony" && harmonyPassive {
			if historyErr != nil {
				return 500, fmt.Errorf("harmony passive history write failed: %w", historyErr)
			}
			logger.Infof("[Push] rid=%s HarmonyOS passive stored for sync: device_key=%s", rid, maskedKey)
			return 200, nil
		}
		return pushToDevice(rid, di, &msg, historyID)
	}

	if len(targets) == 1 {
		code, err := deliver(targets[0])
		if err != nil {
			outcome.Add(targets[0].Platform, pushresult.StatusFailed)
			return code, outcome, err
		}
		if targets[0].Platform == "harmony" && harmonyPassive {
			outcome.Add(targets[0].Platform, pushresult.StatusStored)
		} else {
			outcome.Add(targets[0].Platform, pushresult.StatusSucceeded)
		}
		return code, outcome, nil
	}

	logger.Infof("[Push] rid=%s multi-platform fan-out: device_key=%s targets=%d", rid, maskedKey, len(targets))

	// Fan out concurrently. Succeed if any one delivery succeeds; surface
	// the last failure code only when every target failed.
	var wg sync.WaitGroup
	var mu sync.Mutex
	successCount := 0
	var lastCode int
	var lastErr error
	for _, di := range targets {
		wg.Add(1)
		go func(di *database.DeviceInfo) {
			defer wg.Done()
			code, err := deliver(di)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				outcome.Add(di.Platform, pushresult.StatusFailed)
				lastCode = code
				lastErr = err
			} else {
				if di.Platform == "harmony" && harmonyPassive {
					outcome.Add(di.Platform, pushresult.StatusStored)
				} else {
					outcome.Add(di.Platform, pushresult.StatusSucceeded)
				}
				successCount++
			}
		}(di)
	}
	wg.Wait()
	if successCount > 0 {
		return 200, outcome, nil
	}
	if lastErr != nil {
		return lastCode, outcome, lastErr
	}
	return 500, outcome, fmt.Errorf("all pushes failed for key %s", msg.DeviceKey)
}

// pushToDevice dispatches a single push to the platform-specific channel.
// The PushMessage is shallow-copied per call so concurrent fan-out writes
// distinct DeviceToken fields without racing on the shared struct.
// rid is threaded through to the platform-specific push function for log
// correlation.
func pushToDevice(rid string, deviceInfo *database.DeviceInfo, msg *apns.PushMessage, historyID uint64) (int, error) {
	m := *msg
	m.DeviceToken = deviceInfo.Token
	if deviceInfo.Platform == "harmony" {
		initHarmony()
		logger.Infof("[Push] rid=%s routing to HarmonyOS: device_key=%s", rid, logging.MaskMiddle(m.DeviceKey))
		return pushToHarmony(rid, deviceInfo, &m, historyID)
	}
	logger.Infof("[Push] rid=%s routing to APNs: device_key=%s", rid, logging.MaskMiddle(m.DeviceKey))
	return pushToAPNs(rid, deviceInfo, &m)
}

// readableBody supplies a plain-text fallback for channels that cannot render
// Bark's markdown field. APNs still receives the original body and markdown.
func readableBody(msg *apns.PushMessage) string {
	if ciphertext, _ := msg.ExtParams["ciphertext"].(string); ciphertext != "" {
		return msg.Body
	}
	markdown, _ := msg.ExtParams["markdown"].(string)
	if markdown == "" {
		return msg.Body
	}
	if plain := markdowntext.Plain(markdown); plain != "" {
		return plain
	}
	return msg.Body
}

// pushToAPNs sends notification via APNs
func pushToAPNs(rid string, deviceInfo *database.DeviceInfo, msg *apns.PushMessage) (int, error) {
	code, err := pushAPNs(msg)

	if code == 410 || (code == 400 && strings.Contains(err.Error(), "BadDeviceToken")) {
		logger.Warnf("[Push] rid=%s APNs invalid token, clearing: device_key=%s platform=%s token=%s code=%d",
			rid, logging.MaskMiddle(msg.DeviceKey), deviceInfo.Platform, logging.MaskMiddle(msg.DeviceToken), code)
		_ = db.ClearDeviceTokenByKeyAndPlatform(msg.DeviceKey, deviceInfo.Platform)
	}
	if err != nil {
		logger.Errorf("[Push] rid=%s APNs failed: device_key=%s token=%s code=%d err=%v",
			rid, logging.MaskMiddle(msg.DeviceKey), logging.MaskMiddle(msg.DeviceToken), code, err)
		return 500, fmt.Errorf("push failed: %v", err)
	}
	logger.Infof("[Push] rid=%s APNs success: device_key=%s token=%s code=%d",
		rid, logging.MaskMiddle(msg.DeviceKey), logging.MaskMiddle(msg.DeviceToken), code)
	return 200, nil
}

// pushToHarmony sends notification via Huawei Push Kit (V3 scenario API).
//
// V3 clickAction actionType 0 opens the app; the client routes its data to
// the correct server and detail sheet when Bark action=alert.
// The Bark `level` field has no direct V3 equivalent: passive is stored for
// client sync before this function, while active/timeSensitive/critical all
// use the ordinary alert with actionType 0 (app-side click routing).
func pushToHarmony(rid string, deviceInfo *database.DeviceInfo, msg *apns.PushMessage, historyID uint64) (int, error) {
	if harmonyClient == nil {
		logger.Errorf("[Push] rid=%s HarmonyOS client not initialized: device_key=%s",
			rid, logging.MaskMiddle(msg.DeviceKey))
		return 500, fmt.Errorf("harmony push client is not initialized")
	}

	actionType := 0
	// Huawei V3 requires the notification to carry both title and body;
	// empty-title messages are accepted (hmsCode=0) but silently not
	// displayed on the device. Bark pushes often carry body only (V1 path
	// style), so fall back to the body text as the title.
	title := msg.Title
	if title == "" {
		title = DEFAULT_TITLE
	}

	var dataStr string
	if customData, ok := msg.ExtParams["data"].(string); ok {
		dataStr = customData
	}
	if pushURL, ok := msg.ExtParams["url"].(string); ok {
		dataStr = harmony.MergeClickActionData(dataStr, pushURL)
	}
	clickAction := "alert"
	if value, ok := msg.ExtParams["action"].(string); ok && strings.EqualFold(value, "none") {
		clickAction = "none"
	}
	instanceID := ""
	if gotifyService != nil && historyID != 0 {
		instanceID = gotifyService.InstanceID()
	}
	dataStr = harmony.MergeNoticeClickTarget(dataStr, clickAction, instanceID, historyID)
	// Content snapshot for instant client-side detail rendering: prefer the
	// markdown source (the detail view renders it), falling back to the plain
	// body. The V3 client truncates or drops the copy when the 4KB payload
	// budget runs out, so merging here never risks the send itself.
	snapshotBody := msg.Body
	snapshotMarkdown := false
	if md, _ := msg.ExtParams["markdown"].(string); md != "" {
		snapshotBody = md
		snapshotMarkdown = true
	}
	dataStr = harmony.MergeClickSnapshot(dataStr, &harmony.ClickSnapshot{
		Title:    title,
		Body:     snapshotBody,
		Markdown: snapshotMarkdown,
	})

	// Huawei exposes one notification.image URL. Bark icon has priority;
	// Bark image is the fallback when no icon was supplied.
	iconStr := pushpolicy.HarmonyImageURL(msg.ExtParams)

	// Bark `sound` is the raw ringtone name (shared across platforms);
	// the V3 client appends ".mp3" for the HarmonyOS /resources/rawfile
	// lookup. soundDuration (seconds) only takes effect with a sound;
	// the client clamps it to [1, 60].
	var soundStr string
	if sound, ok := msg.ExtParams["sound"].(string); ok {
		soundStr = sound
	}
	var soundDuration int
	if v, ok := msg.ExtParams["soundduration"]; ok {
		soundDuration, _ = toInt(numberToString(v))
	}
	// Bark `call=1` loops the ringtone for 30 seconds on iOS. HarmonyOS V3
	// has no dedicated flag, but `soundDuration` produces the same looping
	// effect, so map a truthy `call` to 30 seconds when no positive explicit
	// soundDuration was supplied (an explicit value always wins).
	// soundDuration is ignored without a custom `sound`, so only map when a
	// sound name is present.
	if soundStr != "" && soundDuration <= 0 {
		if call, ok := lookupExtrasFold(msg.ExtParams, "call"); ok && isTruthyFlag(call) {
			soundDuration = 30
		}
	}

	// Bark `foregroundShow` controls the V3 notification.foregroundShow
	// field: 1 → true (display notifications while the app is in the
	// foreground), any other value → false. Encrypted placeholder pushes
	// default to 0; other pushes default to 1. An explicit value wins.
	// push() stores an int under the canonical key when one is supplied.
	ciphertext, _ := msg.ExtParams["ciphertext"].(string)
	isEncrypted := strings.TrimSpace(ciphertext) != ""
	foregroundShow := 1
	if isEncrypted {
		foregroundShow = 0
	}
	if v, ok := msg.ExtParams["foregroundShow"]; ok {
		if n, err := toInt(numberToString(v)); err == nil {
			foregroundShow = n
		} else {
			foregroundShow = 0
		}
	}

	// Bark `inboxContent` is the V3 multi-line body; push() normalizes V2
	// JSON arrays and V1 JSON-encoded strings to []string under the
	// lowercase key. When non-empty the V3 client auto-sets style=3.
	var inboxContent []string
	if v, ok := msg.ExtParams["inboxcontent"]; ok {
		inboxContent = toInboxStrings(v)
	}

	// Bark `id` is the notification folding ID on iOS (apns-collapse-id).
	// On HarmonyOS V3 it maps to notification.notifyId (int); a non-numeric
	// or empty id yields 0 (omitted — Push Kit auto-generates one).
	var notifyId int
	if msg.Id != "" {
		if n, err := toInt(msg.Id); err == nil {
			notifyId = n
		}
	}

	var badgeArg *int
	if msg.HasBadge {
		v := msg.Badge
		badgeArg = &v
	}

	// Without Huawei's restricted push-type 2 entitlement, encrypted
	// HarmonyOS messages use an ordinary Alert carrying only safe placeholder
	// content. The opaque ciphertext and IV remain in the stored monitor
	// message, so the app can fetch and decrypt them after the user opens it.
	if isEncrypted {
		placeholderTitle, placeholderBody := pushpolicy.EncryptedPlaceholder(msg.ExtParams)
		// A separately supplied Bark URL is intentionally a click target, not
		// plaintext notification content; it takes precedence over action.
		encryptedClickData := ""
		if pushURL, ok := msg.ExtParams["url"].(string); ok {
			encryptedClickData = harmony.MergeClickActionData(encryptedClickData, pushURL)
		}
		encryptedClickData = harmony.MergeNoticeClickTarget(encryptedClickData, clickAction, instanceID, historyID)
		// The opaque ciphertext travels inside clickAction data when it fits:
		// the client decrypts locally on click and renders the detail without
		// waiting for a history sync. Oversize ciphertext is dropped whole by
		// the V3 budget enforcement, falling back to the classic fetch path.
		iv, _ := msg.ExtParams["iv"].(string)
		encryptedClickData = harmony.MergeClickSnapshot(encryptedClickData, &harmony.ClickSnapshot{
			Ciphertext: ciphertext,
			IV:         iv,
		})
		logger.Infof("[Push] rid=%s HarmonyOS encrypted placeholder push: device_key=%s token=%s notifyId=%d",
			rid, logging.MaskMiddle(msg.DeviceKey), logging.MaskMiddle(deviceInfo.Token), notifyId)
		_, hmsCode, err := pushHarmony(
			[]string{deviceInfo.Token},
			placeholderTitle,
			placeholderBody,
			// Only explicit URL and routing metadata are sent in clear text.
			encryptedClickData,
			"",
			actionType,
			badgeArg,
			soundStr,
			soundDuration,
			foregroundShow,
			nil,
			notifyId,
		)
		if err != nil {
			if hmsCode == 80200001 {
				logger.Warnf("[Push] rid=%s HarmonyOS invalid token, clearing: device_key=%s platform=%s token=%s hmsCode=%d",
					rid, logging.MaskMiddle(msg.DeviceKey), deviceInfo.Platform, logging.MaskMiddle(deviceInfo.Token), hmsCode)
				_ = db.ClearDeviceTokenByKeyAndPlatform(msg.DeviceKey, deviceInfo.Platform)
			}
			return 500, fmt.Errorf("harmony encrypted placeholder push failed (code %d): %w", hmsCode, err)
		}
		return 200, nil
	}

	logger.Infof("[Push] rid=%s HarmonyOS push: device_key=%s token=%s actionType=%d hasImage=%v hasData=%v hasSound=%v foregroundShow=%d inboxLines=%d notifyId=%d",
		rid, logging.MaskMiddle(msg.DeviceKey), logging.MaskMiddle(deviceInfo.Token),
		actionType, iconStr != "", dataStr != "", soundStr != "", foregroundShow, len(inboxContent), notifyId)

	_, hmsCode, err := pushHarmony(
		[]string{deviceInfo.Token},
		title,
		readableBody(msg),
		dataStr,
		iconStr,
		actionType,
		badgeArg,
		soundStr,
		soundDuration,
		foregroundShow,
		inboxContent,
		notifyId,
	)

	if err != nil {
		if hmsCode == 80200001 {
			logger.Warnf("[Push] rid=%s HarmonyOS invalid token, clearing: device_key=%s platform=%s token=%s hmsCode=%d",
				rid, logging.MaskMiddle(msg.DeviceKey), deviceInfo.Platform, logging.MaskMiddle(deviceInfo.Token), hmsCode)
			_ = db.ClearDeviceTokenByKeyAndPlatform(msg.DeviceKey, deviceInfo.Platform)
		}
		logger.Errorf("[Push] rid=%s HarmonyOS failed: device_key=%s token=%s hmsCode=%d err=%v",
			rid, logging.MaskMiddle(msg.DeviceKey), logging.MaskMiddle(deviceInfo.Token), hmsCode, err)
		return 500, fmt.Errorf("harmony push failed (code %d): %v", hmsCode, err)
	}

	logger.Infof("[Push] rid=%s HarmonyOS success: device_key=%s token=%s hmsCode=%d",
		rid, logging.MaskMiddle(msg.DeviceKey), logging.MaskMiddle(deviceInfo.Token), hmsCode)
	return 200, nil
}

// pushDelete withdraws a previously delivered notification identified by
// `id` on every platform bound to the device_key: HarmonyOS targets go
// through the Huawei v1 messages:revoke API, iOS targets receive the
// standard Bark silent push (ContentAvailable) so the Bark app removes the
// notification from the notification center and its local history (needs
// Background App Refresh enabled).
//
// Reached from push() when the request carries a truthy `delete` flag;
// the Bark `id` param is mandatory — both the Huawei revoke API and the
// Bark app locate the notification to remove by it, and it must have been
// sent with the original push (an auto-generated id cannot be referenced
// later). Every other push parameter (title/body/sound/...) is ignored,
// and no monitoring-stream entry is published since no notification is
// delivered. After the platform fan-out (success or failure) the stored
// history message carrying the same extras.id is removed and a
// DeletionByExtraID tombstone is appended to the device's deletion log, so
// already-synced clients delete their local copy on the next
// ?deletedSince= page. An explicit `platform` narrows the target set; a key
// with no remaining target at all is rejected with 400.
func pushDelete(rid string, msg *apns.PushMessage) (int, error) {
	code, _, err := pushDeleteWithOutcome(rid, msg)
	return code, err
}

// pushDeleteWithOutcome implements deletion while retaining per-platform
// outcomes for MCP callers. pushDelete preserves the HTTP-facing signature.
func pushDeleteWithOutcome(rid string, msg *apns.PushMessage) (int, *pushresult.Outcome, error) {
	outcome := &pushresult.Outcome{}
	maskedKey := logging.MaskMiddle(msg.DeviceKey)

	devices, err := db.DevicesByKey(msg.DeviceKey)
	if err != nil {
		if _, probe := wellKnownProbeKeys[msg.DeviceKey]; probe {
			logger.Infof("[Push] rid=%s delete probe path rejected: device_key=%s", rid, maskedKey)
			return 404, outcome, fmt.Errorf("device not found")
		}
		logger.Errorf("[Push] rid=%s delete device not found: device_key=%s err=%v", rid, maskedKey, err)
		return 400, outcome, fmt.Errorf("failed to get device info: %v", err)
	}

	// The Bark app and the Huawei revoke API both need the positive numeric
	// id carried by the original push to locate the notification.
	if notifyId, err := toInt(msg.Id); err != nil || notifyId <= 0 {
		logger.Warnf("[Push] rid=%s delete requires a numeric positive id: device_key=%s id=%q", rid, maskedKey, msg.Id)
		return 400, outcome, fmt.Errorf("delete requires a numeric positive id")
	}

	explicitPlatform, _ := msg.ExtParams["_platform"].(string)
	var harmonyTokens []string
	var iosTargets []*database.DeviceInfo
	for _, di := range devices {
		if di.Token == "" {
			continue
		}
		if explicitPlatform != "" && di.Platform != explicitPlatform {
			continue
		}
		switch di.Platform {
		case "harmony":
			harmonyTokens = append(harmonyTokens, di.Token)
		case "ios":
			iosTargets = append(iosTargets, di)
		}
	}
	if len(harmonyTokens) == 0 && len(iosTargets) == 0 {
		logger.Warnf("[Push] rid=%s delete no target: device_key=%s explicit=%s", rid, maskedKey, explicitPlatform)
		return 400, outcome, fmt.Errorf("no valid device token for key %s", msg.DeviceKey)
	}

	// Withdraw on every available channel; succeed if any one succeeds and
	// surface the last failure code only when all of them failed.
	successCount := 0
	var lastCode int
	var lastErr error
	if len(harmonyTokens) > 0 {
		code, err := revokeHarmonyTokens(rid, msg, harmonyTokens)
		if err != nil {
			outcome.Add("harmony", pushresult.StatusFailed)
			lastCode, lastErr = code, err
		} else {
			outcome.Add("harmony", pushresult.StatusSucceeded)
			successCount++
		}
	}
	for _, di := range iosTargets {
		// Shallow-copy per target so the DeviceToken log field does not
		// alias the shared message struct (same pattern as pushToDevice).
		m := *msg
		m.DeviceToken = di.Token
		code, err := pushToAPNs(rid, di, &m)
		if err != nil {
			outcome.Add("ios", pushresult.StatusFailed)
			lastCode, lastErr = code, err
		} else {
			outcome.Add("ios", pushresult.StatusSucceeded)
			successCount++
		}
	}

	// Clean the server-side history copy of the deleted extras.id and log an
	// extras.id tombstone so already-synced clients drop their local copy on
	// the next deletion-log page. History is device_key-scoped (shared across
	// platforms), so this runs even when `platform` narrowed the target set,
	// and regardless of whether the platform fan-out succeeded. Best-effort:
	// a store failure only logs a warning, never alters the response code.
	if gotifyService != nil {
		if removed, err := gotifyService.DeleteMessageByExtraID(msg.DeviceKey, msg.Id); err != nil {
			logger.Warnf("[Push] rid=%s delete history cleanup failed: device_key=%s id=%q err=%v",
				rid, maskedKey, msg.Id, err)
		} else {
			logger.Infof("[Push] rid=%s delete history cleanup: device_key=%s id=%q removed=%v",
				rid, maskedKey, msg.Id, removed)
		}
	}

	if successCount > 0 {
		logger.Infof("[Push] rid=%s delete ok: device_key=%s harmonyTargets=%d iosTargets=%d",
			rid, maskedKey, len(harmonyTokens), len(iosTargets))
		return 200, outcome, nil
	}
	if lastErr != nil {
		return lastCode, outcome, lastErr
	}
	return 500, outcome, fmt.Errorf("all deletes failed for key %s", msg.DeviceKey)
}

// revokeHarmonyTokens withdraws previously delivered HarmonyOS notifications
// by notifyId (the Bark `id` of the original push) on the given harmony
// tokens. Called from pushDelete for the HarmonyOS targets of a `delete`
// request. An 80200001 (invalid token) response clears the stored harmony
// token, mirroring the push path's dead-token cleanup.
func revokeHarmonyTokens(rid string, msg *apns.PushMessage, tokens []string) (int, error) {
	maskedKey := logging.MaskMiddle(msg.DeviceKey)

	// notifyId is required and must be the positive numeric id carried by
	// the original push (Bark `id` → V3 notification.notifyId).
	notifyId, err := toInt(msg.Id)
	if err != nil || notifyId <= 0 {
		logger.Warnf("[Push] rid=%s delete requires a numeric positive id: device_key=%s id=%q", rid, maskedKey, msg.Id)
		return 400, fmt.Errorf("delete requires a numeric positive id")
	}

	initHarmony()
	if harmonyClient == nil {
		logger.Errorf("[Push] rid=%s HarmonyOS client not initialized for revoke: device_key=%s", rid, maskedKey)
		return 500, fmt.Errorf("harmony push client is not initialized")
	}

	logger.Infof("[Push] rid=%s HarmonyOS revoke: device_key=%s notifyId=%d targets=%d",
		rid, maskedKey, notifyId, len(tokens))

	_, hmsCode, err := revokeHarmony(tokens, notifyId)
	if err != nil {
		if hmsCode == 80200001 {
			logger.Warnf("[Push] rid=%s HarmonyOS revoke invalid token, clearing: device_key=%s platform=harmony targets=%d hmsCode=%d",
				rid, maskedKey, len(tokens), hmsCode)
			_ = db.ClearDeviceTokenByKeyAndPlatform(msg.DeviceKey, "harmony")
		}
		logger.Errorf("[Push] rid=%s HarmonyOS revoke failed: device_key=%s notifyId=%d hmsCode=%d err=%v",
			rid, maskedKey, notifyId, hmsCode, err)
		return 500, fmt.Errorf("harmony revoke failed (code %d): %v", hmsCode, err)
	}

	logger.Infof("[Push] rid=%s HarmonyOS revoke success: device_key=%s notifyId=%d hmsCode=%d targets=%d",
		rid, maskedKey, notifyId, hmsCode, len(tokens))
	return 200, nil
}

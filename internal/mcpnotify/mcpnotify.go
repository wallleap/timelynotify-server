// Package mcpnotify contains testable MCP tool schema and result-formatting
// helpers for the root MCP routes.
package mcpnotify

import (
	"fmt"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/wallleap/timelynotify-server/internal/pushresult"
)

const maxHarmonyNotifyID = 2147483647

// NotifyToolOptions returns the input schema for the notify tool. When
// requireDeviceKey is true the caller must supply device_key in arguments;
// device-specific endpoints omit it because the URL path supplies the key.
func NotifyToolOptions(requireDeviceKey bool) []mcp.ToolOption {
	opts := []mcp.ToolOption{
		mcp.WithDescription("Send a notification through TimelyNotify. Omit platform to fan out to every platform bound to the device_key; pass the same integer id again to overwrite progress/status notifications."),
		// HTTP push custom fields remain valid pass-through payload keys.
		mcp.WithSchemaAdditionalProperties(true),
		mcp.WithString("title", mcp.Description("Notification title")),
		mcp.WithString("subtitle", mcp.Description("Notification subtitle")),
		mcp.WithString("body", mcp.Description("Notification content")),
		mcp.WithString("markdown", mcp.Description("Basic Markdown notification content. Overrides body where Markdown rendering is supported.")),
		mcp.WithString("level",
			mcp.Description("Notification level. HarmonyOS passive is stored for client sync instead of invoking Huawei Push Kit."),
			mcp.Enum("critical", "active", "timeSensitive", "passive"),
		),
		mcp.WithInteger("volume",
			mcp.Description("Alert volume for critical notifications"),
			mcp.DefaultNumber(5),
			mcp.Min(0),
			mcp.Max(10),
		),
		mcp.WithInteger("badge",
			mcp.Description("App icon badge number"),
			mcp.Min(0),
		),
		mcp.WithString("call", mcp.Description("Set to '1' to repeat the notification ringtone")),
		mcp.WithString("sound", mcp.Description("Notification sound name")),
		mcp.WithInteger("soundDuration",
			mcp.Description("Notification ringtone duration in seconds (HarmonyOS only, requires sound)"),
			mcp.Min(1),
			mcp.Max(60),
		),
		mcp.WithString("icon", mcp.Description("Notification icon URL")),
		mcp.WithString("image", mcp.Description("Notification image URL")),
		mcp.WithString("group", mcp.Description("Notification group")),
		mcp.WithString("isArchive", mcp.Description("Set to '1' to save the notification, or '0' to skip saving")),
		mcp.WithInteger("ttl",
			mcp.Description("Time to live in seconds for archived messages"),
			mcp.Min(0),
		),
		mcp.WithString("url", mcp.Description("Click action URL")),
		mcp.WithString("copy", mcp.Description("Text to copy on copy action")),
		mcp.WithString("platform",
			mcp.Description("Optional platform narrow-down. Omitting it delivers to every platform bound to the device_key."),
			mcp.Enum("ios", "harmony"),
		),
		withNotifyID(),
		mcp.WithString("ciphertext", mcp.Description("Base64 ciphertext for encrypted notifications")),
		mcp.WithString("iv", mcp.Description("Initialization vector for encrypted notifications")),
		mcp.WithString("action",
			mcp.Description("Click behavior when no url is supplied"),
			mcp.Enum("alert", "none"),
		),
		mcp.WithString("autoCopy", mcp.Description("Set to '1' to let the client automatically copy copy/body content when it syncs the notification")),
		mcp.WithInteger("foregroundShow",
			mcp.Description("HarmonyOS foreground display: 1 shows notifications while the app is foregrounded, 0 suppresses them"),
			mcp.Min(0),
			mcp.Max(1),
		),
		mcp.WithArray("inboxContent",
			mcp.Description("HarmonyOS multi-line inbox-style notification content"),
			mcp.WithStringItems(),
		),
		mcp.WithString("data", mcp.Description("HarmonyOS custom data payload")),
	}
	if requireDeviceKey {
		opts = append(opts, mcp.WithString("device_key",
			mcp.Required(),
			mcp.Description("Device Key"),
		))
	}
	return opts
}

// DeleteNotificationToolOptions returns the input schema for the explicit
// notification deletion tool. Deletion is intentionally separate from notify
// because it withdraws a visible notification and removes matching history.
func DeleteNotificationToolOptions(requireDeviceKey bool) []mcp.ToolOption {
	opts := []mcp.ToolOption{
		mcp.WithDescription("Delete a notification previously sent with the same integer id. This asks iOS/HarmonyOS to remove the visible notification and also removes the matching server-side history entry; title/body/other notify fields are ignored."),
		mcp.WithSchemaAdditionalProperties(false),
		mcp.WithInteger("id",
			mcp.Required(),
			mcp.Description("Positive numeric id carried by the original notification"),
			mcp.Min(1),
			mcp.Max(maxHarmonyNotifyID),
		),
		mcp.WithString("platform",
			mcp.Description("Optional platform narrow-down. Omitting it deletes on every platform bound to the device_key; server-side history cleanup still applies to the shared key history."),
			mcp.Enum("ios", "harmony"),
		),
	}
	if requireDeviceKey {
		opts = append(opts, mcp.WithString("device_key",
			mcp.Required(),
			mcp.Description("Device Key"),
		))
	}
	return opts
}

// withNotifyID exposes the Bark id in the same shapes accepted by the HTTP
// API: JSON string or integer. Integer values are constrained to the range
// HarmonyOS notifyId supports; strings remain available for iOS/Bark-native
// identifiers. delete_notification is stricter because deletion requires a
// positive numeric id on both platforms.
func withNotifyID() mcp.ToolOption {
	return func(t *mcp.Tool) {
		t.InputSchema.Properties["id"] = map[string]any{
			"description": "Notification identifier as a string or integer. Reusing the same id overwrites the visible notification and server history entry; a positive numeric id is required later when deleting it.",
			"anyOf": []any{
				map[string]any{"type": "string"},
				map[string]any{"type": "integer", "minimum": 0, "maximum": maxHarmonyNotifyID},
			},
		}
	}
}

// ValidatePlatform validates the optional platform narrow-down at the handler
// boundary as defense in depth in addition to input-schema validation.
func ValidatePlatform(value any) (string, error) {
	if value == nil {
		return "", nil
	}
	platform, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("platform must be a string with value ios or harmony")
	}
	platform = strings.ToLower(strings.TrimSpace(platform))
	switch platform {
	case "ios", "harmony":
		return platform, nil
	default:
		return "", fmt.Errorf("platform must be ios or harmony")
	}
}

// FormatNotifyOutcome renders the truthful delivery outcome for an MCP text result.
func FormatNotifyOutcome(outcome *pushresult.Outcome) string {
	targets := outcome.SortedTargets()
	if len(targets) == 0 {
		return "Notification accepted"
	}

	parts := make([]string, 0, len(targets))
	storedCount := 0
	for _, target := range targets {
		switch target.Status {
		case pushresult.StatusStored:
			storedCount++
			parts = append(parts, platformName(target.Platform)+" stored for sync (passive)")
		case pushresult.StatusFailed:
			parts = append(parts, platformName(target.Platform)+" failed")
		default:
			parts = append(parts, platformName(target.Platform)+" delivered")
		}
	}

	if len(targets) == 1 && targets[0].Status == pushresult.StatusStored {
		return "Notification stored for HarmonyOS sync (passive); no push channel was invoked"
	}
	details := strings.Join(parts, "; ")
	switch {
	case outcome.HasFailed() && outcome.HasSuccessfulWork():
		return "Notification partially delivered: " + details
	case outcome.HasFailed():
		return "Notification delivery failed: " + details
	case storedCount > 0:
		return "Notification accepted: " + details
	default:
		return "Notification delivered: " + details
	}
}

// FormatDeleteOutcome renders the platform-specific deletion outcome for an MCP text result.
func FormatDeleteOutcome(outcome *pushresult.Outcome) string {
	targets := outcome.SortedTargets()
	if len(targets) == 0 {
		return "Notification deletion accepted"
	}

	parts := make([]string, 0, len(targets))
	for _, target := range targets {
		if target.Status == pushresult.StatusFailed {
			parts = append(parts, platformName(target.Platform)+" failed")
			continue
		}
		switch target.Platform {
		case "ios":
			parts = append(parts, "iOS deletion signal sent")
		case "harmony":
			parts = append(parts, "HarmonyOS revocation accepted")
		default:
			parts = append(parts, platformName(target.Platform)+" deletion accepted")
		}
	}

	details := strings.Join(parts, "; ")
	switch {
	case outcome.HasFailed() && outcome.HasSuccessfulWork():
		return "Notification deletion partially accepted: " + details
	case outcome.HasFailed():
		return "Notification deletion failed: " + details
	default:
		return "Notification deletion accepted: " + details
	}
}

func platformName(platform string) string {
	switch platform {
	case "ios":
		return "iOS"
	case "harmony":
		return "HarmonyOS"
	default:
		return platform
	}
}

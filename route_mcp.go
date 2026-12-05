package main

import (
	"context"
	"fmt"
	"net/http"

	"github.com/gofiber/adaptor/v2"
	"github.com/gofiber/fiber/v2"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/mritd/logger"
	"github.com/wallleap/timelynotify-server/internal/logging"
	"github.com/wallleap/timelynotify-server/internal/mcpnotify"
)

type contextKey string

const deviceKeyCtxKey contextKey = "device_key"
const ridCtxKey contextKey = "rid"

func init() {
	registerRoute("mcp", func(router fiber.Router) {
		mcpGenericStreamable := setupGenericMCPServer()
		mcpSpecificStreamable := setupSpecificMCPServer()

		// Basic endpoint - requires device_key in tool arguments
		router.All("/mcp", rateLimitMiddleware, func(c *fiber.Ctx) error {
			rid := ridFrom(c)
			return adaptor.HTTPHandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := context.WithValue(r.Context(), ridCtxKey, rid)
				mcpGenericStreamable.ServeHTTP(w, r.WithContext(ctx))
			})(c)
		})

		// Device-specific endpoint - device_key is pre-filled from URL path
		router.All("/mcp/:device_key", rateLimitMiddleware, func(c *fiber.Ctx) error {
			deviceKey := c.Params("device_key")
			rid := ridFrom(c)
			return adaptor.HTTPHandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ctx := context.WithValue(r.Context(), deviceKeyCtxKey, deviceKey)
				ctx = context.WithValue(ctx, ridCtxKey, rid)
				mcpSpecificStreamable.ServeHTTP(w, r.WithContext(ctx))
			})(c)
		})
	})
}

func setupGenericMCPServer() *server.StreamableHTTPServer {
	s := server.NewMCPServer("TimelyNotify MCP Server", version,
		server.WithToolCapabilities(true),
		server.WithInputSchemaValidation(),
		server.WithRecovery(),
	)

	s.AddTool(mcp.NewTool("notify", mcpnotify.NotifyToolOptions(true)...), notifyHandler)
	s.AddTool(mcp.NewTool("delete_notification", mcpnotify.DeleteNotificationToolOptions(true)...), deleteNotificationHandler)
	return server.NewStreamableHTTPServer(s,
		// Disable SSE streaming to avoid long-lived server->client connections on this deployment path.
		server.WithDisableStreaming(true),
	)
}

func setupSpecificMCPServer() *server.StreamableHTTPServer {
	s := server.NewMCPServer("TimelyNotify MCP Server (Specific)", version,
		server.WithToolCapabilities(true),
		server.WithInputSchemaValidation(),
		server.WithRecovery(),
	)

	s.AddTool(mcp.NewTool("notify", mcpnotify.NotifyToolOptions(false)...), notifyHandler)
	s.AddTool(mcp.NewTool("delete_notification", mcpnotify.DeleteNotificationToolOptions(false)...), deleteNotificationHandler)
	return server.NewStreamableHTTPServer(s,
		// Disable SSE streaming to avoid long-lived server->client connections on this deployment path.
		server.WithDisableStreaming(true),
	)
}

func notifyHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, ok := request.Params.Arguments.(map[string]any)
	if !ok {
		logger.Warnf("[MCP] invalid arguments format")
		return mcp.NewToolResultError("Invalid arguments format"), nil
	}

	deviceKey, errResult := mcpDeviceKey(ctx, args)
	if errResult != nil {
		return errResult, nil
	}
	if err := validateMCPPlatform(args); err != nil {
		logger.Warnf("[MCP] invalid platform: device_key=%s err=%v", logging.MaskMiddle(deviceKey), err)
		return mcp.NewToolResultError(err.Error()), nil
	}

	// Extract rid from context (injected by the fiber adaptor wrapper).
	// May be empty when called outside an HTTP request path (tests).
	rid, _ := ctx.Value(ridCtxKey).(string)

	args["device_key"] = deviceKey
	logger.Infof("[MCP] rid=%s notify: device_key=%s", rid, logging.MaskMiddle(deviceKey))

	code, outcome, err := pushWithOutcome(rid, args)
	if err != nil {
		logger.Errorf("[MCP] rid=%s notify failed: device_key=%s code=%d err=%v",
			rid, logging.MaskMiddle(deviceKey), code, err)
		return mcp.NewToolResultError(fmt.Sprintf("Failed to send notification: %v (code %d)", err, code)), nil
	}

	logger.Infof("[MCP] rid=%s notify success: device_key=%s code=%d",
		rid, logging.MaskMiddle(deviceKey), code)
	if isTruthyFlag(args["delete"]) {
		// `delete` remains accepted on notify for backward compatibility with
		// manually constructed calls, even though tool discovery now exposes
		// the safer delete_notification tool instead.
		return mcp.NewToolResultText(mcpnotify.FormatDeleteOutcome(outcome)), nil
	}
	return mcp.NewToolResultText(mcpnotify.FormatNotifyOutcome(outcome)), nil
}

func deleteNotificationHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, ok := request.Params.Arguments.(map[string]any)
	if !ok {
		logger.Warnf("[MCP] invalid delete arguments format")
		return mcp.NewToolResultError("Invalid arguments format"), nil
	}

	deviceKey, errResult := mcpDeviceKey(ctx, args)
	if errResult != nil {
		return errResult, nil
	}
	if err := validateMCPPlatform(args); err != nil {
		logger.Warnf("[MCP] invalid delete platform: device_key=%s err=%v", logging.MaskMiddle(deviceKey), err)
		return mcp.NewToolResultError(err.Error()), nil
	}

	rid, _ := ctx.Value(ridCtxKey).(string)
	pushArgs := map[string]any{
		"device_key": deviceKey,
		"delete":     true,
		"id":         args["id"],
	}
	if platform, _ := args["platform"].(string); platform != "" {
		pushArgs["platform"] = platform
	}

	logger.Infof("[MCP] rid=%s delete_notification: device_key=%s", rid, logging.MaskMiddle(deviceKey))
	code, outcome, err := pushWithOutcome(rid, pushArgs)
	if err != nil {
		logger.Errorf("[MCP] rid=%s delete_notification failed: device_key=%s code=%d err=%v",
			rid, logging.MaskMiddle(deviceKey), code, err)
		return mcp.NewToolResultError(fmt.Sprintf("Failed to delete notification: %v (code %d)", err, code)), nil
	}

	logger.Infof("[MCP] rid=%s delete_notification success: device_key=%s code=%d",
		rid, logging.MaskMiddle(deviceKey), code)
	return mcp.NewToolResultText(mcpnotify.FormatDeleteOutcome(outcome)), nil
}

func mcpDeviceKey(ctx context.Context, args map[string]any) (string, *mcp.CallToolResult) {
	var deviceKey string
	if val, ok := args["device_key"]; ok {
		if tmpDeviceKey, ok := val.(string); ok {
			deviceKey = tmpDeviceKey
		}
	}
	if val := ctx.Value(deviceKeyCtxKey); val != nil {
		if tmpDeviceKey, ok := val.(string); ok {
			deviceKey = tmpDeviceKey
		}
	}
	if len(deviceKey) == 0 {
		logger.Warnf("[MCP] device_key is required")
		return "", mcp.NewToolResultError("device_key is required")
	}
	return deviceKey, nil
}

func validateMCPPlatform(args map[string]any) error {
	value, ok := args["platform"]
	if !ok {
		return nil
	}
	platform, err := mcpnotify.ValidatePlatform(value)
	if err != nil {
		return err
	}
	args["platform"] = platform
	return nil
}

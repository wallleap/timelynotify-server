package mcpnotify

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func propertyType(t *testing.T, tool mcp.Tool, name string) string {
	t.Helper()
	property, ok := tool.InputSchema.Properties[name].(map[string]any)
	if !ok {
		t.Fatalf("property %q missing or malformed: %#v", name, tool.InputSchema.Properties[name])
	}
	typeValue, ok := property["type"].(string)
	if !ok {
		t.Fatalf("property %q type missing: %#v", name, property)
	}
	return typeValue
}

func TestNotifyToolSchemaExposesSupportedFields(t *testing.T) {
	tool := mcp.NewTool("notify", NotifyToolOptions(true)...)

	for _, name := range []string{"badge", "volume", "soundDuration", "ttl", "foregroundShow"} {
		if got := propertyType(t, tool, name); got != "integer" {
			t.Errorf("property %q type = %q, want integer", name, got)
		}
	}
	for _, name := range []string{"platform", "ciphertext", "iv", "action", "autoCopy", "data"} {
		if got := propertyType(t, tool, name); got != "string" {
			t.Errorf("property %q type = %q, want string", name, got)
		}
	}
	if got := propertyType(t, tool, "inboxContent"); got != "array" {
		t.Errorf("inboxContent type = %q, want array", got)
	}
	idProperty, ok := tool.InputSchema.Properties["id"].(map[string]any)
	if !ok {
		t.Fatalf("id property missing or malformed: %#v", tool.InputSchema.Properties["id"])
	}
	variants, ok := idProperty["anyOf"].([]any)
	if !ok || len(variants) != 2 {
		t.Errorf("id anyOf = %#v, want string/integer variants", idProperty["anyOf"])
	}

	platform, ok := tool.InputSchema.Properties["platform"].(map[string]any)
	if !ok {
		t.Fatalf("platform property missing: %#v", tool.InputSchema.Properties)
	}
	values, ok := platform["enum"].([]string)
	if !ok || len(values) != 2 || values[0] != "ios" || values[1] != "harmony" {
		t.Errorf("platform enum = %#v, want [ios harmony]", platform["enum"])
	}
	if _, ok := tool.InputSchema.Properties["delete"]; ok {
		t.Error("notify schema must not advertise delete; use delete_notification")
	}
	if len(tool.InputSchema.Required) != 1 || tool.InputSchema.Required[0] != "device_key" {
		t.Errorf("required = %#v, want [device_key]", tool.InputSchema.Required)
	}
	if additional, ok := tool.InputSchema.AdditionalProperties.(bool); !ok || !additional {
		t.Errorf("notify additionalProperties = %#v, want true", tool.InputSchema.AdditionalProperties)
	}
}

func TestDeleteNotificationToolSchema(t *testing.T) {
	tool := mcp.NewTool("delete_notification", DeleteNotificationToolOptions(true)...)

	if got := propertyType(t, tool, "id"); got != "integer" {
		t.Errorf("id type = %q, want integer", got)
	}
	if got := propertyType(t, tool, "platform"); got != "string" {
		t.Errorf("platform type = %q, want string", got)
	}
	required := map[string]bool{}
	for _, name := range tool.InputSchema.Required {
		required[name] = true
	}
	if !required["device_key"] || !required["id"] || len(required) != 2 {
		t.Errorf("required = %#v, want device_key and id", tool.InputSchema.Required)
	}
	for _, name := range []string{"title", "body", "sound", "delete"} {
		if _, ok := tool.InputSchema.Properties[name]; ok {
			t.Errorf("delete_notification schema unexpectedly exposes %q", name)
		}
	}
	if additional, ok := tool.InputSchema.AdditionalProperties.(bool); !ok || additional {
		t.Errorf("delete_notification additionalProperties = %#v, want false", tool.InputSchema.AdditionalProperties)
	}
}

func TestValidatePlatform(t *testing.T) {
	for _, valid := range []string{"ios", "harmony", " Harmony "} {
		if _, err := ValidatePlatform(valid); err != nil {
			t.Errorf("ValidatePlatform(%q) unexpected error: %v", valid, err)
		}
	}
	for _, invalid := range []any{"android", "", 1, true} {
		if _, err := ValidatePlatform(invalid); err == nil {
			t.Errorf("ValidatePlatform(%v) succeeded, want error", invalid)
		}
	}
	if got, err := ValidatePlatform(nil); err != nil || got != "" {
		t.Errorf("ValidatePlatform(nil) = %q, %v; want empty, nil", got, err)
	}
}

func callToolForValidationTest(t *testing.T, srv *server.MCPServer, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "notify",
			"arguments": args,
		},
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	response, ok := srv.HandleMessage(context.Background(), payload).(mcp.JSONRPCResponse)
	if !ok {
		t.Fatalf("HandleMessage() response type = %T, want JSONRPCResponse", response)
	}
	result, ok := response.Result.(*mcp.CallToolResult)
	if !ok {
		t.Fatalf("HandleMessage() result type = %T, want *CallToolResult", response.Result)
	}
	return result
}

func validationTestText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if len(result.Content) == 0 {
		t.Fatal("CallToolResult content is empty")
	}
	text, ok := result.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatalf("content type = %T, want TextContent", result.Content[0])
	}
	return text.Text
}

func TestNotifyToolInputValidation(t *testing.T) {
	srv := server.NewMCPServer("test", "test", server.WithInputSchemaValidation())
	called := false
	srv.AddTool(mcp.NewTool("notify", NotifyToolOptions(true)...), func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		called = true
		return mcp.NewToolResultText("ok"), nil
	})

	tests := []struct {
		name        string
		args        map[string]any
		wantErrPart string
	}{
		{
			name:        "invalid platform enum",
			args:        map[string]any{"device_key": "device", "platform": "android"},
			wantErrPart: "/platform",
		},
		{
			name:        "fractional badge",
			args:        map[string]any{"device_key": "device", "badge": 1.5},
			wantErrPart: "/badge",
		},
		{
			name:        "negative delete id",
			args:        map[string]any{"device_key": "device", "id": -1},
			wantErrPart: "/id",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called = false
			result := callToolForValidationTest(t, srv, tt.args)
			if !result.IsError {
				t.Fatalf("validation result = success, want error: %#v", result)
			}
			if text := validationTestText(t, result); !strings.Contains(text, tt.wantErrPart) {
				t.Fatalf("validation error %q does not contain %q", text, tt.wantErrPart)
			}
			if called {
				t.Fatal("handler called for invalid input")
			}
		})
	}

	called = false
	result := callToolForValidationTest(t, srv, map[string]any{
		"device_key": "device",
		"platform":   "harmony",
		"badge":      1,
		"id":         "progress-1",
		// Undeclared legacy delete remains accepted because the schema is
		// permissive about custom pass-through properties; discovery steers
		// new callers to delete_notification instead.
		"delete": true,
	})
	if result.IsError {
		t.Fatalf("valid input rejected: %s", validationTestText(t, result))
	}
	if !called {
		t.Fatal("handler not called for valid input")
	}
}

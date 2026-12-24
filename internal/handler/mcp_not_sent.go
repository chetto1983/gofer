package handler

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpSendTools are the tools that send a message (mcpMessageMeta): mail through
// mcpCompose, and invitations and answers through the calendar's routes.
var mcpSendTools = map[string]bool{
	"send_message": true, "reply_to_message": true, "forward_message": true,
	"create_event": true, "update_event": true, "respond_to_event": true,
}

type mcpMayHaveSentKey struct{}

// mcpMayHaveSent records whether the message of the call in ctx may have gone
// out. Outside such a call it does nothing.
func mcpMayHaveSent(ctx context.Context, may bool) {
	if state, ok := ctx.Value(mcpMayHaveSentKey{}).(*bool); ok {
		*state = may
	}
}

// mcpSayNothingWentOut marks the error of a send that failed before its
// message was queued, or before the calendar's provider was asked to save the
// event or answer. A client that isn't told so must take any failure for a
// message that may have gone out, and can't let the person try again. It
// wraps the whole call, as the SDK refuses wrong arguments before the tool runs.
func mcpSayNothingWentOut(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.GetParams().(*mcp.CallToolParamsRaw)
		if !ok || !mcpSendTools[call.Name] {
			return next(ctx, method, req)
		}
		may := false
		result, err := next(context.WithValue(ctx, mcpMayHaveSentKey{}, &may), method, req)
		failed, ok := result.(*mcp.CallToolResult)
		if err != nil || !ok || !failed.IsError || may || len(failed.Content) != 1 {
			return result, err
		}
		reason, ok := failed.Content[0].(*mcp.TextContent)
		if !ok {
			return result, err
		}
		text, err := json.Marshal(map[string]string{"outcome": "rejected", "code": "not_sent", "message": reason.Text, "effect": "none"})
		if err != nil {
			return result, nil
		}
		failed.Content = []mcp.Content{&mcp.TextContent{Text: string(text)}}
		return failed, nil
	}
}

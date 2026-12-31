package handler

import (
	"errors"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpMessageFieldsKey names, in a tool's _meta, the arguments that are the
// text of the message a call sends, in the order to show them. A client that
// asks a person before the call can offer them to be changed. An empty list
// is a message with no text of its own.
const mcpMessageFieldsKey = "message_fields"

// mcpMessageUnlessKey names the arguments that, when true, keep the call
// from sending its message.
const mcpMessageUnlessKey = "message_unless"

// mcpMessageKindKey says, in a tool's _meta, what the message a call sends is.
// The arguments alone don't tell: a forward reads like a reply, and yet sends
// the whole original with its attachments.
const mcpMessageKindKey = "message_kind"

const (
	mcpMessageNew              = "new"
	mcpMessageReply            = "reply"
	mcpMessageForward          = "forward"
	mcpMessageInvitation       = "invitation"
	mcpMessageInvitationUpdate = "invitation_update"
	mcpMessageInvitationAnswer = "invitation_answer"
)

// mcpMessageMeta is the _meta of a tool that sends a message of kind to the
// addresses in recipients (mcpRecipientFields), with its text in text,
// unless one of the arguments in unless is true.
func mcpMessageMeta(kind string, recipients, text []string, unless ...string) mcp.Meta {
	meta := mcpRecipientFields(recipients...)
	meta[mcpMessageKindKey] = kind
	meta[mcpMessageFieldsKey] = text
	if len(unless) > 0 {
		meta[mcpMessageUnlessKey] = unless
	}
	return meta
}

// mcpCheckOneBody refuses a message given both as plain text and as HTML. A
// person who approves or changes one of them would send the other unseen. It
// is for a tool's own input: a reply's text also holds the quoted original.
func mcpCheckOneBody(body, htmlBody string) error {
	if strings.TrimSpace(body) != "" && strings.TrimSpace(htmlBody) != "" {
		return errors.New("give body or html_body, not both: send the text once, as plain text or as HTML")
	}
	return nil
}

package handler

import (
	"errors"
	"fmt"
	"net/mail"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

// mcpRecipientFieldsKey names, in a tool's _meta, the arguments whose values
// are the addresses a call sends to. A client that limits who may be written
// to, such as an assistant running a task on its own, reads them to check a
// call before it is made.
const mcpRecipientFieldsKey = "recipient_fields"

// mcpRecipientFields is the _meta of a tool that sends to the addresses in
// fields.
func mcpRecipientFields(fields ...string) mcp.Meta {
	return mcp.Meta{mcpRecipientFieldsKey: fields}
}

// mcpReplyRecipients works out who a reply to original goes to: its sender,
// or with replyAll also everyone else in its To and Cc except the user's own
// addresses (own, lower-cased). A message the user sent is answered to its
// To, own addresses included.
func mcpReplyRecipients(original *models.Email, own map[string]bool, replyAll bool) (to, cc []string) {
	to = []string{mcpFormatAddress(original.From)}
	if replyAll {
		for _, c := range original.To {
			if !own[strings.ToLower(c.Email)] && !strings.EqualFold(c.Email, original.From.Email) {
				to = append(to, mcpFormatAddress(c))
			}
		}
		for _, c := range original.CC {
			if !own[strings.ToLower(c.Email)] {
				cc = append(cc, mcpFormatAddress(c))
			}
		}
	}
	if own[strings.ToLower(original.From.Email)] && len(original.To) > 0 {
		to = nil
		for _, c := range original.To {
			to = append(to, mcpFormatAddress(c))
		}
	}
	return to, cc
}

// mcpCheckReplyRecipients refuses a reply unless declared, the addresses the
// caller says it goes to, names every address in to and cc, and nothing else
// but the user's own addresses. Addresses compare without their names and
// case. to and cc are read as the compose form reads them, so what is checked
// is what is sent. An entry of declared holds one address.
func mcpCheckReplyRecipients(declared, to, cc []string, own map[string]bool) error {
	var computed []string
	want := map[string]bool{}
	for _, list := range [][]string{to, cc} {
		addresses, err := message.ParseAddressList(strings.Join(list, ", "))
		if err != nil {
			return fmt.Errorf("could not read the addresses this reply goes to: %w", err)
		}
		for _, a := range addresses {
			address := strings.ToLower(strings.TrimSpace(a.Address))
			if !want[address] {
				want[address] = true
				computed = append(computed, address)
			}
		}
	}
	if len(computed) == 0 {
		return errors.New("this message has no address to reply to")
	}
	mismatch := fmt.Errorf("recipients must be exactly the addresses this reply goes to: %s", strings.Join(computed, ", "))
	if len(declared) == 0 {
		return mismatch
	}
	given := map[string]bool{}
	for _, entry := range declared {
		a, err := mail.ParseAddress(strings.TrimSpace(entry))
		if err != nil {
			return fmt.Errorf("recipients: %q is not one address", entry)
		}
		address := strings.ToLower(a.Address)
		if !want[address] && !own[address] {
			return mismatch
		}
		given[address] = true
	}
	for _, address := range computed {
		if !given[address] {
			return mismatch
		}
	}
	return nil
}

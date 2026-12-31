package handler

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpSendersSession is mcpWriteSessionFor with more to send as. The owner's
// account comes first and has the identity sales@example.com, with a name and
// a Reply-To of its own; a second account, second@example.com, comes after it.
// Both have the identity desk@example.com.
func mcpSendersSession(t *testing.T, mailboxes []string, scopes ...string) (*Handler, *storage.DB, string, func(string, map[string]any) (map[string]any, bool, string)) {
	t.Helper()
	h, db, ticket, call := mcpWriteSessionFor(t, mailboxes, scopes...)
	seedSalesIdentity(t, db)
	mcpAddAccount(t, db, "second-account", "imap", "second@example.com", 1)
	if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{
		{ID: "second-drafts", AccountID: "second-account", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true},
	}); err != nil {
		t.Fatal(err)
	}
	for account, name := range map[string]string{"victim-account": "Front desk", "second-account": "Back desk"} {
		mcpAddIdentity(t, db, account, name, "desk@example.com")
	}
	return h, db, ticket, call
}

func mcpAddAccount(t *testing.T, db *storage.DB, id, provider, address string, order int) {
	t.Helper()
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO accounts (id, user_id, provider, email_address, display_name, smtp_host, smtp_port, username, sort_order) VALUES (?, 'owner', ?, ?, ?, '127.0.0.1', 1, ?, ?)`,
		id, provider, address, id, address, order); err != nil {
		t.Fatal(err)
	}
}

func mcpAddIdentity(t *testing.T, db *storage.DB, account, name, address string) {
	t.Helper()
	if _, err := db.SaveAccountIdentityGuarded(t.Context(), "owner", models.Identity{AccountID: account, Name: name, Email: address}, nil); err != nil {
		t.Fatal(err)
	}
}

// mcpLeavesAs is how the message a tool reported leaves: its account, its From
// and Reply-To headers, its envelope, and the name of the identity it is sent
// as. It is what a recipient sees, not what the tool says.
func mcpLeavesAs(t *testing.T, db *storage.DB, out map[string]any) string {
	t.Helper()
	id, _ := out["send_id"].(string)
	send, err := db.GetOutgoingSend(t.Context(), id)
	if err != nil {
		t.Fatalf("queued send %q: %v", id, err)
	}
	var snapshot outgoingMessageSnapshot
	if err := json.Unmarshal(send.MessageJSON, &snapshot); err != nil {
		t.Fatal(err)
	}
	identity := ""
	if snapshot.IdentityID != "" {
		identities, err := db.ListAccountIdentities(t.Context(), "owner", send.AccountID)
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range identities {
			if i.ID == snapshot.IdentityID {
				identity = i.Name + "/" + i.Email
			}
		}
	}
	return fmt.Sprintf("%s: %v, reply to %v, envelope %s, identity %q", send.AccountID, mimeAddresses(t, send.MIMEData, "From"), mimeAddresses(t, send.MIMEData, "Reply-To"), send.EnvelopeFrom, identity)
}

// mcpRefuses checks that a call is refused in words that hold every one of
// want and none of not, and that it wrote nothing.
func mcpRefuses(t *testing.T, db *storage.DB, call func(string, map[string]any) (map[string]any, bool, string), tool string, args map[string]any, want, not []string) {
	t.Helper()
	before := mcpWritten(t, db)
	_, isErr, text := call(tool, args)
	if !isErr {
		t.Errorf("%s with %v was not refused: %s", tool, args, text)
		return
	}
	effect, reason := mcpNotSentEffect(t, tool, text)
	if effect != "none" {
		t.Errorf("%s with %v does not say that nothing went out: %s", tool, args, text)
	}
	for _, part := range want {
		if !strings.Contains(reason, part) {
			t.Errorf("%s with %v: %s\nlacks %q", tool, args, reason, part)
		}
	}
	for _, part := range not {
		if strings.Contains(reason, part) {
			t.Errorf("%s with %v: %s\ntells of %q", tool, args, reason, part)
		}
	}
	if after := mcpWritten(t, db); after != before {
		t.Errorf("%s with %v was refused and wrote %d messages or sends", tool, args, after-before)
	}
}

const (
	mcpLeavesOwn     = `victim-account: ["Owner" <owner@example.com>], reply to [], envelope owner@example.com, identity ""`
	mcpLeavesSales   = `victim-account: ["Owner Sales" <sales@example.com>], reply to ["Sales Team" <team@example.com>], envelope sales@example.com, identity "Owner Sales/sales@example.com"`
	mcpLeavesSupport = `victim-account: ["Example Support" <support@example.com>], reply to [], envelope support@example.com, identity "Example Support/support@example.com"`
	mcpLeavesSecond  = `second-account: ["second-account" <second@example.com>], reply to [], envelope second@example.com, identity ""`
)

func mcpNote(more map[string]any) map[string]any {
	args := map[string]any{"to": []string{"sam@example.net"}, "subject": "Lunch on Friday?", "body": "Are you free?"}
	for name, value := range more {
		args[name] = value
	}
	return args
}

// A message leaves from the address it names, an account's own or an
// identity's, sent now, later or in a draft's place.
func TestMCPSendLeavesFromTheAddressItNames(t *testing.T) {
	_, db, _, call := mcpSendersSession(t, nil, MCPScopeMailSend)
	at := time.Now().Add(2 * time.Hour).UTC().Truncate(5 * time.Minute).Format(time.RFC3339)
	for given, want := range map[string]struct{ address, leaves string }{
		"owner@example.com":      {"owner@example.com", mcpLeavesOwn},
		" OWNER@Example.com\n":   {"owner@example.com", mcpLeavesOwn},
		"sales@example.com":      {"sales@example.com", mcpLeavesSales},
		"\tSales@EXAMPLE.com ":   {"sales@example.com", mcpLeavesSales},
		"support@example.com":    {"support@example.com", mcpLeavesSupport},
		"second@example.com":     {"second@example.com", mcpLeavesSecond},
		"Second@Example.Com":     {"second@example.com", mcpLeavesSecond},
		"  support@Example.com ": {"support@example.com", mcpLeavesSupport},
	} {
		draft, isErr, text := call("save_draft", mcpNote(map[string]any{"from": given}))
		if isErr {
			t.Fatalf("save_draft from %q: %s", given, text)
		}
		for how, more := range map[string]map[string]any{"now": nil, "later": {"send_at": at}, "a draft": {"draft_id": draft["draft_id"], "draft": "Lunch on Friday?"}} {
			out, isErr, text := call("send_message", mcpWith(mcpNote(more), "from", given))
			if isErr {
				t.Errorf("send %s from %q: %s", how, given, text)
				continue
			}
			if got := mcpLeavesAs(t, db, out); got != want.leaves || out["from"] != want.address {
				t.Errorf("send %s from %q says %v and leaves as\n%s\nwant\n%s", how, given, out["from"], got, want.leaves)
			}
		}
	}
}

// An address mail can't be sent from is refused with the ones it can, whether
// it is nobody's, another user's, not one address, or missing.
func TestMCPSendRefusesAnAddressOfNobody(t *testing.T) {
	_, db, _, call := mcpSendersSession(t, nil, MCPScopeMailSend)
	mcpAddAccount(t, db, "family", "dav", "family@example.com", -1)
	mcpAddAccount(t, db, "local", "local", "", -2)
	all := []string{`"owner@example.com"`, `"support@example.com"`, `"sales@example.com"`, `"second@example.com"`, `"desk@example.com"`}
	at := time.Now().Add(2 * time.Hour).UTC().Truncate(5 * time.Minute).Format(time.RFC3339)
	for _, from := range []string{"", " \n", "alex@example.org", "attacker@example.com", "family@example.com", "Owner <owner@example.com>", "owner@example.com, sales@example.com", "owner@example.com\u200b", "owner"} {
		for _, more := range []map[string]any{nil, {"send_at": at}, {"draft_id": "<plan@example.com>", "draft": "Plan"}, {"through": " "}} {
			mcpRefuses(t, db, call, "send_message", mcpWith(mcpNote(more), "from", from), all, []string{"attacker", "family"})
		}
	}
	// Left out, the SDK refuses the call before Gofer sees it.
	mcpRefuses(t, db, call, "send_message", mcpNote(nil), []string{"missing properties", `"from"`}, nil)
	mcpRefuses(t, db, call, "send_message", mcpNote(map[string]any{"from": nil}), []string{"/properties/from", `has type "null", want "string"`}, nil)
	mcpRefuses(t, db, call, "send_message", mcpNote(map[string]any{"from": "owner@example.com", "account_id": "victim-account"}), []string{"account_id"}, nil)
}

func TestMCPSendWithoutAnAccountThatSends(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE accounts SET provider = 'dav' WHERE id = 'victim-account'`); err != nil {
		t.Fatal(err)
	}
	for _, through := range []string{"", "owner@example.com"} {
		mcpRefuses(t, db, call, "send_message", mcpNote(map[string]any{"from": "owner@example.com", "through": through}), []string{"no account to send from"}, nil)
	}
}

// An address of no account or identity is sent through the account that
// through names, and only through that one.
func TestMCPSendThroughAnAccount(t *testing.T) {
	_, db, _, call := mcpSendersSession(t, nil, MCPScopeMailSend)
	mcpAddAccount(t, db, "family", "dav", "family@example.com", -1)
	mcpAddAccount(t, db, "local", "local", "", -2)
	args := func(from, through string) map[string]any {
		return mcpNote(map[string]any{"from": from, "through": through, "from_name": "Alex"})
	}
	const alex = `["Alex" <alex@example.org>], reply to [], envelope alex@example.org, identity ""`
	for _, c := range []struct{ from, through, leaves string }{
		{"alex@example.org", "second@example.com", "second-account: " + alex},
		{"alex@example.org", " Owner@EXAMPLE.com ", "victim-account: " + alex},
		// Not needed, but true: it changes nothing.
		{"owner@example.com", "owner@example.com", mcpLeavesOwn},
		{"sales@example.com", "Owner@example.com", mcpLeavesSales},
		// Two accounts have this one: the first sends it, or the one named.
		{"desk@example.com", "", `victim-account: ["Front desk" <desk@example.com>], reply to [], envelope desk@example.com, identity "Front desk/desk@example.com"`},
		{"desk@example.com", "owner@example.com", `victim-account: ["Front desk" <desk@example.com>], reply to [], envelope desk@example.com, identity "Front desk/desk@example.com"`},
		{"desk@example.com", "second@example.com", `second-account: ["Back desk" <desk@example.com>], reply to [], envelope desk@example.com, identity "Back desk/desk@example.com"`},
	} {
		out, isErr, text := call("send_message", args(c.from, c.through))
		if isErr {
			t.Errorf("from %q through %q: %s", c.from, c.through, text)
			continue
		}
		if got := mcpLeavesAs(t, db, out); got != c.leaves {
			t.Errorf("from %q through %q leaves as\n%s\nwant\n%s", c.from, c.through, got, c.leaves)
		}
	}

	accounts := []string{"through", `"owner@example.com"`, `"second@example.com"`}
	for _, through := range []string{"nobody@example.org", "attacker@example.com", "family@example.com", "sales@example.com", "victim-account", "Owner <owner@example.com>"} {
		for _, from := range []string{"alex@example.org", "owner@example.com"} {
			mcpRefuses(t, db, call, "send_message", args(from, through), accounts, []string{"family", "attacker"})
		}
	}
	mcpRefuses(t, db, call, "send_message", args("owner@example.com", "second@example.com"), []string{`"owner@example.com" belongs to the account "owner@example.com"`, "leave through out"}, nil)
	mcpRefuses(t, db, call, "send_message", args("Sales@example.com", "second@example.com"), []string{`"sales@example.com" belongs to the account "owner@example.com"`}, nil)
	// Not one address, so none to send as.
	mcpRefuses(t, db, call, "send_message", args("Owner <owner@example.com>", "second@example.com"), []string{"not an email address"}, nil)
	mcpRefuses(t, db, call, "send_message", args("", "second@example.com"), []string{"from must be"}, nil)

	mcpAddAccount(t, db, "third-account", "imap", "Second@example.com", 2)
	for _, from := range []string{"alex@example.org", "desk@example.com", "second@example.com"} {
		mcpRefuses(t, db, call, "send_message", args(from, "second@example.com"), []string{"two accounts have the address"}, nil)
	}
	// The address itself still sends, from the first of the two.
	out, isErr, text := call("send_message", mcpNote(map[string]any{"from": "second@example.com"}))
	if isErr || mcpLeavesAs(t, db, out) != mcpLeavesSecond {
		t.Errorf("send from an address of two accounts: %v %s", out, text)
	}
}

// An identity that is turned off, or whose mailbox is no longer shared, sends
// nothing: not by itself, nor typed for another account to send.
func TestMCPSendRefusesAnIdentityPutAside(t *testing.T) {
	for state, putAside := range map[string]func(*storage.DB, *testing.T) error{
		"turned off": func(db *storage.DB, t *testing.T) error {
			return db.SetSharedMailboxEnabled(t.Context(), "victim-account", "support@example.com", false)
		},
		"no longer shared": func(db *storage.DB, t *testing.T) error {
			for range 5 {
				if _, _, err := db.ApplySharedMailboxDiscovery(t.Context(), "victim-account", nil, true, time.Now().Add(48*time.Hour)); err != nil {
					return err
				}
			}
			return nil
		},
	} {
		t.Run(state, func(t *testing.T) {
			_, db, _, call := mcpSendersSession(t, nil, MCPScopeMailSend)
			if err := putAside(db, t); err != nil {
				t.Fatal(err)
			}
			identities, err := db.ListAccountIdentities(t.Context(), "owner", "victim-account")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(identities, func(i models.Identity) bool { return i.Email == "support@example.com" && !i.Usable() }) {
				t.Fatalf("the identity is not put aside: %+v", identities)
			}
			want := []string{"support@example.com is turned off or its mailbox is no longer shared", `"owner@example.com"`, `"sales@example.com"`}
			for _, through := range []string{"", "owner@example.com", "second@example.com"} {
				mcpRefuses(t, db, call, "send_message", mcpNote(map[string]any{"from": "Support@example.com", "through": through}), want, []string{`"support@example.com"`})
			}
			// Another account that has the address, in use, still sends.
			mcpAddIdentity(t, db, "second-account", "Support", "support@example.com")
			out, isErr, text := call("send_message", mcpNote(map[string]any{"from": "support@example.com"}))
			if isErr || !strings.HasPrefix(mcpLeavesAs(t, db, out), "second-account: ") {
				t.Errorf("send from an address in use in another account: %v %s", out, text)
			}

			// A reply refuses it too.
			hello := mcpSaveMessage(t, db, "<lunch@example.net>", "alex@example.net", []string{"owner@example.com"}, nil)
			for tool, args := range mcpAnswers(hello, "alex@example.net", "Lunch on Friday?") {
				mcpRefuses(t, db, call, tool, mcpWith(args, "from", "support@example.com"), append(want, `leaves from "owner@example.com"`), []string{`"support@example.com"`})
			}
		})
	}
}

// mcpAnswers are the calls that answer and pass on a message, without a from.
func mcpAnswers(id, recipient, subject string) map[string]map[string]any {
	return map[string]map[string]any{
		"reply_to_message": {"message_id": id, "original_subject": subject, "recipients": []string{recipient}, "body": "Sure."},
		"forward_message":  {"message_id": id, "to": []string{"sam@example.net"}, "original_subject": subject, "body": "See below."},
	}
}

// Naming the address Gofer works out for a reply or a forward sends it as
// naming none did, with the same name, Reply-To and identity. The wanted
// values are those of the tools when from could be left out.
func TestMCPReplyFromTheUsualAddress(t *testing.T) {
	_, db, ticket, call := mcpSendersSession(t, nil, MCPScopeMailSend)
	ctx := t.Context()
	if err := db.SetChosenCatchAllDomainsGuarded(ctx, "owner", "victim-account", []string{"robin.example"}, nil); err != nil {
		t.Fatal(err)
	}
	// Two identities of one address: the message's From says which one.
	mcpAddIdentity(t, db, "victim-account", "Night shift", "sales@example.com")
	save := func(internetID, fromName, from, to string) string {
		t.Helper()
		if _, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{AccountID: "victim-account", FolderID: "own-inbox", InternetMessageID: internetID, FromName: fromName, FromEmail: from, Subject: "Your order", Snippet: "Shipped", ToRecipients: []storage.Recipient{{Email: to}}}); err != nil {
			t.Fatal(err)
		}
		mcpSaveTestBodies(t, db)
		id, _ := db.GetMessageLocalIDByInternetIDInternal(ctx, "victim-account", internetID)
		return strconv.FormatInt(id, 10)
	}
	for _, c := range []struct{ what, id, recipient, subject, from, leaves string }{
		{"the account's own address", save("<own@example.net>", "Store", "store@example.net", "owner@example.com"), "store@example.net", "Your order", "Owner@example.com", mcpLeavesOwn},
		{"an identity", save("<sales@example.net>", "Store", "store@example.net", "sales@example.com"), "store@example.net", "Your order", " sales@example.com", mcpLeavesSales},
		{"the second identity of an address", save("<night@example.com>", "Night shift", "sales@example.com", "store@example.net"), "store@example.net", "Your order", "SALES@example.com",
			`victim-account: ["Night shift" <sales@example.com>], reply to [], envelope sales@example.com, identity "Night shift/sales@example.com"`},
		{"a shared mailbox", ticket, "customer@example.net", "Ticket", "support@example.com", mcpLeavesSupport},
		{"a catch-all address", save("<order@example.net>", "Store", "store@example.net", "Orders@robin.example"), "store@example.net", "Your order", "orders@ROBIN.example",
			`victim-account: ["Owner" <Orders@robin.example>], reply to [], envelope Orders@robin.example, identity ""`},
	} {
		for tool, args := range mcpAnswers(c.id, c.recipient, c.subject) {
			args["from"] = c.from
			out, isErr, text := call(tool, args)
			if isErr {
				t.Errorf("%s from %s: %s", tool, c.what, text)
				continue
			}
			if got := mcpLeavesAs(t, db, out); got != c.leaves {
				t.Errorf("%s from %s leaves as\n%s\nwant\n%s", tool, c.what, got, c.leaves)
			}
		}
	}
}

// Another address of the message's own account sends too. Any other is refused
// with the one Gofer would use, for a draft as well: sending it later uses the
// address it holds.
func TestMCPReplyFromAnotherAddress(t *testing.T) {
	_, db, ticket, call := mcpSendersSession(t, nil, MCPScopeMailSend)
	ctx := t.Context()
	if err := db.SetChosenCatchAllDomainsGuarded(ctx, "owner", "victim-account", []string{"robin.example"}, nil); err != nil {
		t.Fatal(err)
	}
	order := mcpSaveMessage(t, db, "<order@example.net>", "store@example.net", []string{"orders@robin.example"}, nil)
	for from, leaves := range map[string]string{"owner@example.com": mcpLeavesOwn, "Sales@example.com": mcpLeavesSales, "support@example.com": mcpLeavesSupport} {
		for tool, args := range mcpAnswers(order, "store@example.net", "Lunch on Friday?") {
			out, isErr, text := call(tool, mcpWith(args, "from", from))
			if isErr {
				t.Errorf("%s from %s: %s", tool, from, text)
				continue
			}
			if got := mcpLeavesAs(t, db, out); got != leaves {
				t.Errorf("%s from %s leaves as\n%s\nwant\n%s", tool, from, got, leaves)
			}
		}
	}

	for _, c := range []struct{ id, recipient, subject, usual string }{
		{order, "store@example.net", "Lunch on Friday?", "orders@robin.example"},
		{ticket, "customer@example.net", "Ticket", "support@example.com"},
	} {
		want := []string{fmt.Sprintf("leaves from %q", c.usual), `"owner@example.com"`, `"sales@example.com"`}
		// Another account's address would leave through this one.
		for _, from := range []string{"", " ", "second@example.com", "alex@example.org", "other@robin.example", "attacker@example.com", "Orders <orders@robin.example>"} {
			for tool, args := range mcpAnswers(c.id, c.recipient, c.subject) {
				for _, draft := range []bool{false, true} {
					mcpRefuses(t, db, call, tool, mcpWith(mcpWith(args, "from", from), "draft_only", draft), want, []string{`"second@example.com"`, "attacker"})
				}
			}
		}
	}
	for tool, args := range mcpAnswers(order, "store@example.net", "Lunch on Friday?") {
		mcpRefuses(t, db, call, tool, args, []string{"missing properties", `"from"`}, nil)
		mcpRefuses(t, db, call, tool, mcpWith(args, "from", nil), []string{"/properties/from", `has type "null", want "string"`}, nil)
	}

	// All the wrong values are told at once, so the next call can be right.
	for tool, args := range mcpAnswers(order, "eve@example.org", "Another") {
		want := []string{`"Lunch on Friday?"`, `leaves from "orders@robin.example"`}
		if tool == "reply_to_message" {
			want = append(want, "store@example.net")
		}
		mcpRefuses(t, db, call, tool, mcpWith(args, "from", "alex@example.org"), want, nil)
	}

	// Mail kept in Local folders is answered from an account that can send
	// (upstream c3131363): here the second account, named in from as usual.
	if _, err := db.Write().ExecContext(ctx, `UPDATE accounts SET provider = 'local', email_address = '' WHERE id = 'victim-account'`); err != nil {
		t.Fatal(err)
	}
	for tool, args := range mcpAnswers(order, "store@example.net", "Lunch on Friday?") {
		for _, from := range []string{"", "sales@example.com"} {
			mcpRefuses(t, db, call, tool, mcpWith(args, "from", from), []string{`leaves from "second@example.com"`}, nil)
		}
		out, isErr, text := call(tool, mcpWith(args, "from", "second@example.com"))
		if isErr {
			t.Errorf("%s from second@example.com: %s", tool, text)
			continue
		}
		if got := mcpLeavesAs(t, db, out); got != mcpLeavesSecond {
			t.Errorf("%s from second@example.com leaves as\n%s\nwant\n%s", tool, got, mcpLeavesSecond)
		}
	}
}

// A reply and a forward name the subject of the message they answer or pass
// on, which the person asked about the call could not see otherwise.
func TestMCPAnswersNameTheOriginalSubject(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailSend)
	ctx := t.Context()
	// A message without a subject is named in English, as the tools show it.
	if err := db.SetUISettings(ctx, "owner", map[string]string{"language": "it"}); err != nil {
		t.Fatal(err)
	}
	prefixes := map[string]string{"reply_to_message": "Re: ", "forward_message": "Fwd: "}
	for _, c := range []struct {
		stored       string
		right, wrong []string
		real         string
	}{
		{"Ticket", []string{"Ticket", " Ticket\n"}, []string{"", "ticket", "Re: Ticket", "Fwd: Ticket", "Hello there", "(no subject)", "Ticket\u200b"}, `"Ticket"`},
		{"Offer,  \"revised\"", []string{`Offer, "revised"`}, []string{"Offer, revised"}, `"Offer, \"revised\""`},
		{"", []string{"(no subject)"}, []string{"", "(nessun oggetto)"}, `"(no subject)"`},
	} {
		if _, err := db.Write().ExecContext(ctx, `UPDATE messages SET subject = ? WHERE id = ?`, c.stored, ticket); err != nil {
			t.Fatal(err)
		}
		for tool, args := range mcpAnswers(ticket, "customer@example.net", "") {
			args["from"] = "support@example.com"
			for _, subject := range c.wrong {
				named := mcpWith(args, "original_subject", subject)
				mcpRefuses(t, db, call, tool, named, []string{"original_subject", c.real}, nil)
				mcpRefuses(t, db, call, tool, mcpWith(named, "draft_only", true), []string{"original_subject", c.real}, nil)
			}
			for _, subject := range c.right {
				out, isErr, text := call(tool, mcpWith(args, "original_subject", subject))
				if isErr || out["subject"] != prefixes[tool]+c.stored {
					t.Errorf("%s of %q named %q: %v %s", tool, c.stored, subject, out, text)
				}
			}
		}
	}
	for tool, args := range mcpAnswers(ticket, "customer@example.net", "") {
		args["from"] = "support@example.com"
		delete(args, "original_subject")
		mcpRefuses(t, db, call, tool, args, []string{"missing properties", `"original_subject"`}, nil)
	}
}

// A token limited to some mailboxes sends only as those, and its refusals name
// no others.
func TestMCPLimitedTokenNamesOnlyItsAddresses(t *testing.T) {
	limited := []string{mcpSharedMailboxKey("victim-account", "support@example.com")}
	_, db, ticket, call := mcpSendersSession(t, limited, MCPScopeMailSend)
	others := []string{`"owner@example.com"`, `"sales@example.com"`, `"desk@example.com"`, `"second@example.com"`}
	for _, from := range []string{"", "alex@example.org"} {
		mcpRefuses(t, db, call, "send_message", mcpNote(map[string]any{"from": from}), []string{`"support@example.com"`}, append(others, "owner@", "sales@", "desk@", "second"))
	}
	// An address of an account list_accounts hides is as unknown as any other.
	mcpRefuses(t, db, call, "send_message", mcpNote(map[string]any{"from": "second@example.com"}), []string{`"support@example.com"`}, append(others, "may not send as"))
	for _, from := range []string{"owner@example.com", "Sales@example.com", "desk@example.com"} {
		mcpRefuses(t, db, call, "send_message", mcpNote(map[string]any{"from": from}), []string{"may not send as " + strings.ToLower(from), `"support@example.com"`}, others)
	}
	// The account list_accounts shows it may be named, but not one it hides,
	// and nothing else is sent through either.
	mcpRefuses(t, db, call, "send_message", mcpNote(map[string]any{"from": "alex@example.org", "through": "owner@example.com"}), []string{"may not send as alex@example.org"}, []string{"second"})
	mcpRefuses(t, db, call, "send_message", mcpNote(map[string]any{"from": "alex@example.org", "through": "second@example.com"}), []string{"through"}, []string{"second"})
	mcpRefuses(t, db, call, "send_message", mcpNote(map[string]any{"from": "second@example.com", "through": "owner@example.com"}), []string{"may not send as second@example.com"}, []string{`"second@example.com"`})
	for _, through := range []string{"", "owner@example.com"} {
		if out, isErr, text := call("send_message", mcpNote(map[string]any{"from": "support@example.com", "through": through})); isErr || mcpLeavesAs(t, db, out) != mcpLeavesSupport {
			t.Errorf("send as the token's mailbox through %q: %v %s", through, out, text)
		}
	}
	for tool, args := range mcpAnswers(ticket, "customer@example.net", "Ticket") {
		for _, from := range []string{"", "alex@example.org"} {
			mcpRefuses(t, db, call, tool, mcpWith(args, "from", from), []string{`leaves from "support@example.com"`}, append(others, "owner@", "sales@", "desk@", "second"))
		}
		mcpRefuses(t, db, call, tool, mcpWith(args, "from", "owner@example.com"), []string{"may not send as owner@example.com", `leaves from "support@example.com"`}, others)
		if out, isErr, text := call(tool, mcpWith(args, "from", "support@example.com")); isErr || mcpLeavesAs(t, db, out) != mcpLeavesSupport {
			t.Errorf("%s as the token's mailbox: %v %s", tool, out, text)
		}
	}
}

// When a limited token may not send as the address Gofer would use, it is told
// the ones it may instead.
func TestMCPLimitedTokenAnswersFromItsOwnAddress(t *testing.T) {
	_, db, _, call := mcpSendersSession(t, []string{mcpOwnMailboxKey("victim-account")}, MCPScopeMailSend)
	id := mcpSaveMessage(t, db, "<lunch@example.net>", "alex@example.net", []string{"support@example.com"}, nil)
	for tool, args := range mcpAnswers(id, "alex@example.net", "Lunch on Friday?") {
		mcpRefuses(t, db, call, tool, mcpWith(args, "from", ""), []string{`"owner@example.com"`, `"sales@example.com"`}, []string{"support"})
		mcpRefuses(t, db, call, tool, mcpWith(args, "from", "support@example.com"), []string{"may not send as support@example.com", `"owner@example.com"`}, []string{`"support@example.com"`})
		if out, isErr, text := call(tool, mcpWith(args, "from", "owner@example.com")); isErr || mcpLeavesAs(t, db, out) != mcpLeavesOwn {
			t.Errorf("%s as the token's own address: %v %s", tool, out, text)
		}
	}
}

// A token whose one mailbox has no address in use can send nothing, and is
// told no address of the others.
func TestMCPLimitedTokenWithoutAnAddress(t *testing.T) {
	_, db, ticket, call := mcpSendersSession(t, []string{mcpSharedMailboxKey("victim-account", "support@example.com")}, MCPScopeMailSend)
	identities, err := db.ListSharedMailboxIdentities(t.Context(), "victim-account")
	if err != nil || len(identities) != 1 {
		t.Fatalf("shared mailboxes' identities = %+v, %v", identities, err)
	}
	if err := db.SetSharedIdentityActive(t.Context(), "owner", "victim-account", identities[0].IdentityID, false); err != nil {
		t.Fatal(err)
	}
	calls := mcpAnswers(ticket, "customer@example.net", "Ticket")
	calls["send_message"] = mcpNote(nil)
	for tool, args := range calls {
		for _, from := range []string{"", "support@example.com", "owner@example.com"} {
			mcpRefuses(t, db, call, tool, mcpWith(args, "from", from), []string{"may not send from any address"}, []string{"@"})
		}
	}
}

// When Gofer can't read whose the address is, nothing is sent.
func TestMCPSendRefusesWhenTheAddressesCantBeRead(t *testing.T) {
	_, db, ticket, call := mcpSendersSession(t, nil, MCPScopeMailSend)
	calls := mcpAnswers(ticket, "customer@example.net", "Ticket")
	calls["send_message"] = mcpNote(map[string]any{"through": "owner@example.com"})
	if _, err := db.Write().ExecContext(t.Context(), `DROP TABLE account_identities`); err != nil {
		t.Fatal(err)
	}
	for tool, args := range calls {
		for _, from := range []string{"owner@example.com", "support@example.com"} {
			mcpRefuses(t, db, call, tool, mcpWith(args, "from", from), []string{"account_identities"}, nil)
		}
	}
}

// On a managed server another person's address is nobody's.
func TestManagedMCPSendKnowsOnlyTheUsersAddresses(t *testing.T) {
	f := newManagedMCPFixture(t)
	sam := f.session(t, managedMCPSam)
	f.seedMailbox(t, managedMCPAlex, "alex", "me@example.org", "Lunch on Friday?")
	mailbox := f.seedMailbox(t, managedMCPSam, "sam", "sam@example.org", "Quarterly numbers")
	answers := mcpAnswers(mailbox.messageIDs[0], "alex@example.com", "Quarterly numbers")
	answers["send_message"] = mcpNote(nil)
	for tool, args := range answers {
		refusal := func(more map[string]any, address string) string {
			t.Helper()
			for name, value := range args {
				if more[name] == nil {
					more[name] = value
				}
			}
			_, result := mcpCall[map[string]any](t, sam, tool, more)
			effect, reason := mcpNotSentEffect(t, tool, mcpResultText(result))
			if !result.IsError || effect != "none" || !strings.Contains(reason, `"sam@example.org"`) {
				t.Errorf("%s with %v: %s", tool, more, reason)
			}
			return strings.ReplaceAll(reason, address, "ADDRESS")
		}
		theirs, nobodys := refusal(map[string]any{"from": "me@example.org"}, "me@example.org"), refusal(map[string]any{"from": "no@example.org"}, "no@example.org")
		if theirs != nobodys {
			t.Errorf("%s from Alex's address: %s\nfrom nobody's: %s", tool, theirs, nobodys)
		}
		if tool == "send_message" {
			refusal(map[string]any{"from": "alex@example.net", "through": "me@example.org"}, "me@example.org")
		}
		if _, result := mcpCall[map[string]any](t, sam, tool, mcpWith(args, "from", "sam@example.org")); result.IsError {
			t.Errorf("%s from Sam's address: %s", tool, mcpResultText(result))
		}
	}
}

// The three tools need the address, and save_draft, which sends nothing,
// takes what it took.
func TestMCPSendToolsTakeTheirSender(t *testing.T) {
	type schema struct {
		Properties map[string]struct{ Description string }
		Required   []string
	}
	schemas, descriptions := map[string]schema{}, map[string]string{}
	for _, raw := range mcpToolsListJSON(t) {
		var tool struct {
			Name, Description string
			InputSchema       schema
		}
		if err := json.Unmarshal(raw, &tool); err != nil {
			t.Fatal(err)
		}
		schemas[tool.Name], descriptions[tool.Name] = tool.InputSchema, tool.Description
	}
	for name, required := range map[string][]string{"send_message": {"from"}, "reply_to_message": {"from", "message_id", "original_subject", "recipients"}, "forward_message": {"from", "message_id", "original_subject", "to"}} {
		s := schemas[name]
		slices.Sort(s.Required)
		if !slices.Equal(s.Required, required) {
			t.Errorf("%s requires %v, want %v", name, s.Required, required)
		}
		if _, ok := s.Properties["account_id"]; ok {
			t.Errorf("%s still takes account_id", name)
		}
		if !strings.Contains(s.Properties["from"].Description, "list_accounts") {
			t.Errorf("%s does not say where the addresses are: %s", name, s.Properties["from"].Description)
		}
		// Asked to prepare an answer, a model would save a draft of it.
		if name != "send_message" && !strings.Contains(s.Properties["draft_only"].Description, "only when the user asked for a draft") {
			t.Errorf("%s does not say when to save a draft: %s", name, s.Properties["draft_only"].Description)
		}
		for _, only := range []string{"through", "draft"} {
			if _, ok := s.Properties[only]; ok != (name == "send_message") {
				t.Errorf("%s takes %s: %v", name, only, ok)
			}
		}
	}
	var got []string
	for name := range schemas["save_draft"].Properties {
		got = append(got, name)
	}
	slices.Sort(got)
	if want := []string{"account_id", "attachments", "bcc", "body", "cc", "draft_id", "from", "from_name", "html_body", "subject", "to"}; !slices.Equal(got, want) || len(schemas["save_draft"].Required) != 0 {
		t.Errorf("save_draft takes %v and requires %v, want %v and nothing", got, schemas["save_draft"].Required, want)
	}
}

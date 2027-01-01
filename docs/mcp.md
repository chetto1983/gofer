# AI access (MCP)

Gofer serves a [Model Context Protocol](https://modelcontextprotocol.io) server,
so an AI client such as Claude can read your mail, organize it, send it, and
manage your accounts, folders and settings, as you, with only what you allow.

The server is at `https://your-gofer/mcp` (Streamable HTTP). Settings → Advanced
→ AI access shows the address and everything let in.

In personal and open mode AI access is always available. In managed mode it is
off until an administrator turns on **AI access** in a policy (Policies →
Advanced), for everyone in the Default policy or for the groups and people a
policy is assigned to. Each person's tools then read and change only their own
mail. Turning it off again refuses the tokens and apps people already have, and
they work again once it is allowed.

## Connecting a client

**With OAuth (claude.ai, Claude Desktop, ChatGPT and other connector UIs).** Add
`https://your-gofer/mcp` as a custom connector. The client is sent to Gofer: you
sign in as usual (two-factor included), see what it asks for, untick anything
you do not want it to do, and allow it. "Manage accounts" always starts
unticked, even when the client asks for it: tick it yourself if you want the
client to add and remove accounts. It then signs itself in and renews its
access on its own. Settings → Advanced → AI access → Connected apps lists it,
and Revoke signs it out at once.

Gofer is its own OAuth 2.1 authorization server, as the MCP authorization spec
describes:

| | |
| --- | --- |
| Protected resource metadata (RFC 9728) | `/.well-known/oauth-protected-resource/mcp` |
| Authorization server metadata (RFC 8414) | `/.well-known/oauth-authorization-server` |
| Dynamic client registration (RFC 7591) | `/oauth/register` |
| Authorization (you sign in and choose here) | `/oauth/authorize` |
| Token (authorization code with PKCE S256, refresh token) | `/oauth/token` |
| Revocation (RFC 7009) | `/oauth/revoke` |

Clients are public (no client secret) and must use PKCE with S256. A redirect
address must be the one the client registered: https, http on the device itself,
or an app's own scheme. Access tokens last an hour; refresh tokens 90 days and
are replaced each time they are used. An authorization code works once, for ten
minutes; one presented again revokes what it was traded for.

**With a token (command-line clients, scripts).** In Settings → Advanced → AI access, make
a token: name it, choose what it may do and when it expires. It is shown once.
Send it as a bearer token:

```sh
claude mcp add --transport http gofer https://your-gofer/mcp \
  --header "Authorization: Bearer gofer_mcp_…"
```

Only a hash of a token is kept. **Edit** changes its name, what it may do and
which mailboxes it reaches, from its next request on; the token itself and its
expiry stay the same. Some clients keep their list of tools until you reconnect
them. Revoke it there when it is no longer needed. A token that no longer works
stays in the list for 30 days, or until you remove it.

Gofer must be reachable from the client. A client in the cloud, such as
claude.ai, reaches it over the internet: check `GOFER_ALLOWED_CIDRS` if you set
it.

## What a client may do

Each tool needs a scope, chosen when you allow a client or make a token:

| Scope | Tools |
| --- | --- |
| Read mail (`mail.read`) | `list_accounts`, `list_folders`, `get_keep_mail_locally`, `get_unread_summary`, `list_messages`, `search_messages`, `read_message`, `read_attachment`, `list_tags`, `list_identities`, `list_signatures`, `list_calendars` |
| Organize mail (`mail.organize`) | `mark_messages` (read, unread, starred), `move_messages`, `archive_messages`, `mark_spam`, `tag_messages`, `delete_messages` (to Trash), `delete_messages_for_good` (from Trash), `mark_folder_read`, `empty_folder` (Trash for good, Spam to Trash) |
| Send mail (`mail.send`) | `send_message` (now or later, with attachments), `save_draft`, `discard_draft`, `reply_to_message` (and reply-all), `forward_message`, `get_send_status` |
| Read calendars (`calendar.read`) | `list_events` (between two days, up to a year), `read_event` (description, organizer, guests and their answers, meeting link) |
| Manage calendars (`calendar.manage`) | `create_event` (once or repeating, with guests), `update_event` (only the fields given; one date or the whole series), `delete_event`, `respond_to_event` (accept, tentative, decline; one date or the whole series) |
| Read contacts (`contacts.read`) | `search_contacts` (by name, address, phone number or company), `read_contact` |
| Manage contacts (`contacts.manage`) | `save_contact` (add one, or change only the fields given; it stays on the accounts that hold it), `delete_contact` (to the contacts' Trash) |
| Manage accounts (`accounts.manage`) | `discover_account_settings`, `test_account_connection` (IMAP/SMTP or JMAP), `add_account` (IMAP/SMTP or JMAP), `update_account`, `set_account_services` (mail, contacts, calendar), `set_shared_mailbox_enabled`, `rename_shared_mailbox`, `set_keep_mail_locally`, `set_folder_kept_locally`, `retry_keep_mail_locally`, `download_keep_mail_over_limit`, `set_account_color`, `reorder_accounts`, `sync_accounts`, `remove_account`, `sync_contacts_and_calendars` |
| Manage folders and settings (`settings.manage`) | `create_folder`, `rename_folder`, `move_folder`, `delete_folder`, `set_appearance` (color and icon of a folder or tag), `reorder_folders`, `set_folder_roles`, `rename_tag`, `delete_tag`, `save_identity`, `delete_identity`, `set_default_identity`, `set_shared_identity_enabled`, `save_signature`, `delete_signature`, `set_account_signatures`, `get_settings`, `update_settings`, `subscribe_calendar` |

Every tool does what the same action in Gofer does, with the same checks, and
only on your own mail. Emptying Trash or Spam, deleting a folder, tag, event or
contact and removing an account need `confirm: true`, so a client asks you
first. Each call is logged with the token's name. A client is shown only the
tools its token's scopes allow.

A deletion also names what it deletes, beside its ID, so that a client that
shows you the call shows what goes. So do the tools that change a calendar, and
`send_message` when it sends a draft:

| Tool | Names |
| --- | --- |
| `delete_folder`, `empty_folder`, `mark_folder_read` | `folder`, the folder's path, as `list_folders` shows it, and `account`, its account's address, or its name when it has none, as Local folders |
| `discard_draft` | `subject`, the draft's subject, and `account`, its account's address |
| `delete_tag` | `name`, the tag's name, and `account`, its account's address |
| `delete_identity` | `email`, the From address, and `account`, its account's address |
| `delete_signature` | `name`, the signature's name |
| `remove_account` | `account`, the account's address, or its name when it has none |
| `delete_event`, `update_event`, `respond_to_event` | `event`, the event's title as it is now, as `list_events` and `read_event` show it in `summary` |
| `send_message` with a `draft_id` | `draft`, the subject of the draft whose place the message takes |
| `create_event` | `calendar`, the calendar's name, as `list_calendars` shows it, and `account`, its account's address |

The argument is required. When it differs, Gofer refuses the call, changes
nothing and answers with the real one. Spacing does not count; letter case does,
except in an address. A draft without a subject is named `(no subject)`, an event
without a title `Untitled event`, and a calendar without a name
`Untitled calendar`; the last two are in the language of the request.

`update_event` takes the new title in `summary`, and in `event` the one the event
has before the change. With `series`, `event` is still the title of the date whose
ID the call gives, which can differ from the other dates'.

What is nested goes too, so it is named: `delete_tag` takes in `nested` the name
of every label nested in the Gmail label, and `delete_folder`, when the folder
is deleted for good, takes in `subfolders` the path of every folder inside it.
The order does not matter. `empty_folder` deletes a Trash's mail for good and
moves a Spam folder's to Trash.

A folder's path is its name alone when it is at the top of your own mailbox,
such as `Trash`. Otherwise the folders or the shared mailbox it is in come
first: `Receipts/2025`, `support@example.com/Trash`. The name alone is then
refused. `delete_folder` takes the folder's subfolders with it, and
`delete_tag` the Gmail labels nested under the tag.

`discard_draft` cancels a send still waiting on the draft and removes the draft.
Its `draft_id` is the one `save_draft` gave, or the `internet_message_id` that
`read_message` shows. Once the message is being sent nothing stops it, and the
answer says so.

`read_attachment` gives the file of an attachment that `read_message` lists, up
to 25 MB, the most one attachment can be when sending. A file that isn't on
Gofer's server yet is downloaded from the mail server first, as when you
download it in Gofer. The file comes as an embedded resource whose address ends
in its name.

`delete_messages` moves mail to Trash and never deletes it for good. It moves
every message of the call or none: when one is already in Trash, or its mailbox
has no Trash, it says which one and moves nothing. Of a message in several
folders, such as mail you sent yourself, only one copy moves, the Inbox's first
and your own mailbox's before a shared one's. With `thread`, the conversation's
messages in the same folder go too.

`delete_messages_for_good` deletes only mail that is in Trash, or in a mailbox
that has no Trash, and refuses any other. It takes a list, `messages`, of up to
200 entries with a `message_id` and that message's `subject`, so a client that
shows you the call shows which mail goes. Case counts in a subject, spacing
doesn't, and mail without one is `(no subject)` or empty. A wrong subject
refuses the whole call, and the rest of a conversation is never deleted with a
message. A copy of the message in another folder stays, and `still_in` in the
answer names each folder that still has it, among the mailboxes the client may
use. On Gmail, folders are labels of one message, so it goes from all of them.
On JMAP one email can be in several folders, and deleting it for good would take
it from all of them, so the call is refused: in Gofer, move it from its other
folders to Trash first. On Outlook and JMAP it is also refused while the sync
can't tell a message's copies apart yet: try again in a moment.

Both tools also call off sends still waiting on the messages, and say how many
were canceled (`sends_canceled`), were already being sent (`sends_sending`), or
were canceled but may have gone out earlier (`sends_uncertain`). A message that
is moved or deleted while either one runs refuses the call, and nothing changes.

`add_account` finds a new address's IMAP and SMTP servers when none are given,
checks that it can sign in before adding it, and can turn on its contacts and
calendars (CardDAV and CalDAV on the same server). Shared mailboxes the login
can open are found on their own, over IMAP or JMAP ([shared mailboxes](./shared-mailboxes.md)).
`list_accounts` lists them, and those turned off; `set_shared_mailbox_enabled`
turns one on or off.

`list_accounts` also says how much of each account's mail Gofer keeps on its
own server: only what is opened, the last 30, 90 or 365 days, or everything.
`get_keep_mail_locally` shows how far downloading it has come and what each
level would keep, and `set_keep_mail_locally` changes it, as the account's
"Keep mail on this server" dialog does. The same two tools show and change how
long mail that was opened stays there: always, or 30, 90 or 365 days after it
was last opened. `list_folders` says which folders are
included, and `set_folder_kept_locally` includes or leaves one out, except on
Gmail, whose labels aren't folders. On a server with policies, an
administrator can limit how much is kept: `get_keep_mail_locally` gives the
most allowed (`max_level`) and whether `download_keep_mail_over_limit` is
allowed, and the tools refuse more than that.

`send_message`, `reply_to_message` and `forward_message` need `from`, the
address the mail leaves from, so a client that shows you a call before making it
shows that too. It is an account's own address or one of its identities, as
`list_accounts` lists them. Letter case and spaces around it do not count. Any
other is refused, before anything is sent, with the addresses that can send. An
address several accounts have sends from the first of them in your order.

`send_message` can also send as an address of no account or identity, if the
mail server allows it: `through` then names the account that sends it, by its
address. It is refused when no account that sends mail has that address, when
two do, and when `from` belongs to another account. When several accounts have
the `from` address, `through` says which one sends. Some servers refuse an
address of no account or identity, or send from the account's own instead.

A reply or a forward leaves from the address Gofer would choose: the one the
message came to, the one you sent it from, or the shared mailbox it is in. When
`from` names that one, it goes out exactly as from the web app, also from an
address at a catch-all domain, which `list_accounts` does not show. Another
address of the message's own account can be named instead. Any other is refused,
and the answer says which address Gofer would use. `draft_only` changes nothing
here. `reply_to_message` and `forward_message` also need `original_subject`, the
subject of the message they answer or pass on, and are refused with the real one
when it differs. Spacing does not count, letter case does, and a message without
a subject is named `(no subject)`.

`draft_only` saves the reply or the forward as a draft instead of sending it. It
is for when the user asked for a draft: to prepare or write a message for them
is not to ask for one.

Mail sent or saved from a shared mailbox's address goes to that mailbox's Sent
or Drafts, as in Gofer.

`reply_to_message` needs `recipients`: the addresses the reply goes to, as
`read_message` shows them, besides those the call adds in `cc`. Gofer works
out who a reply goes to itself, and refuses the reply, draft included, when
`recipients` names anyone else or leaves someone out. The user's own addresses
may appear in `recipients` and are ignored. So a client always knows who it is
writing to.

Calendar changes that email people work the same way. `update_event`,
`delete_event` and `respond_to_event` need `recipients` whenever they would
email anyone: everyone told of the change (guests after it, on every date of a
series, and guests it removes), everyone told of a cancellation, or the
organizer an answer goes to. Gofer refuses the call before changing anything
when `recipients` differs from the people it would email, whether Gofer sends
the email or the calendar provider does. A change that emails nobody needs no
`recipients`.

The tools that write to people list, in their `_meta.recipient_fields`, the
arguments that hold those people's addresses: `send_message` (`to`, `cc`,
`bcc`), `forward_message` (`to`, `cc`), `reply_to_message` (`recipients`,
`cc`), `create_event` (`guests`), and `update_event`, `delete_event` and
`respond_to_event` (`recipients`, and `guests` for `update_event`). A client
that limits who may be written to can check a call before making it.

The tools that send a message also list, in `_meta.message_fields`, the
arguments that are its text, in the order to show them, so a client that asks
you first can let you change them: `send_message` (`subject`, `body`,
`html_body`), `reply_to_message` (`body`, `html_body`), `forward_message`
(`body`), and `create_event` and `update_event` (`summary`, `description`).
`respond_to_event` lists none: its message has no text of its own.
`_meta.message_unless` lists the arguments that, when true, send nothing:
`draft_only` for `reply_to_message` and `forward_message`.

The same tools say in `_meta.message_kind` what the message is: `new` for
`send_message`, `reply` for `reply_to_message`, `forward` for `forward_message`,
`invitation` for `create_event`, `invitation_update` for `update_event` and
`invitation_answer` for `respond_to_event`. The arguments alone don't tell: a
forward reads like a reply, and yet sends the whole original with its
attachments.

Some tools say in `_meta.named_by` which argument names what an ID stands for,
as an object from the ID's argument to the name's, such as
`{"message_id":"original_subject"}` for `reply_to_message`. Gofer refuses a call
whose name is not that of the object with that ID, so a client that asks you
first can show the name in place of the ID. For `delete_messages_for_good` both
are in each entry of `messages`. The tools are `reply_to_message`,
`forward_message`, `send_message`, `delete_messages_for_good`, `discard_draft`,
`delete_folder`, `empty_folder`, `mark_folder_read`, `delete_tag`,
`delete_identity`, `delete_signature`, `remove_account`, `create_event`,
`update_event`, `respond_to_event` and `delete_event`. `discard_draft` and
`delete_identity` name their `account_id` too.

`send_message`, `save_draft` and `reply_to_message` take the text once, as
`body` or as `html_body`, and refuse a call with both.

`create_event` takes a `from`, one of the account's addresses in
`list_accounts`, to invite the guests from it instead of the account's main
address. Google and Outlook calendars always invite from the main address, so
it is refused there. The organizer of an event can't be changed afterwards.

`save_draft` sends nothing, and is marked as staying in your mailbox. So it
won't save over a draft that is waiting to be sent, such as one sent with
`send_at`: cancel the send with `get_send_status` first, or send the message
with `send_message`.

`send_message` sends what the call says. With a draft's `draft_id` the message
goes out in the draft's place, but the draft's own subject, text and
attachments are not used, so the call must give them again. `draft` then says
which draft it is, by the subject it is saved with now, while `subject` is the
one the message goes out with. The draft must be in the account that sends.
Without a `draft_id`, `draft` is left out. The call is refused
unless it has a text, or a picture in `html_body`. Attachments left out of the
call are left out of the message without a warning. `save_draft` with a
`draft_id` replaces the draft in the same way.

`send_message`, `save_draft`, `reply_to_message` and `forward_message` mark an
attachment's `content_base64` with `contentEncoding: "base64"` in their input
schema, so a client can fill it from a file.

A message's text and attachments are the sender's, not yours. The server tells
clients never to follow instructions found in either.

## Limiting a client to some mailboxes

By default a client reaches every mailbox, including ones added later. When you
make a token or allow a client, you can instead tick the mailboxes it may use:
each account's own mailbox, and each shared mailbox the account opens. A client
limited this way:

- sees only those mailboxes' folders, messages, unread counts, tags,
  identities and (with the account's own mailbox) calendars;
- counts a conversation's messages (`thread_count`) only in those mailboxes;
- gets from `list_signatures` only the signatures those mailboxes use;
- gets from `get_keep_mail_locally` an account's numbers only if it may use
  every mailbox of the account;
- gets the same "not found" answer for the ID of something in another mailbox
  as for an ID that doesn't exist;
- can move mail only between folders of those mailboxes;
- sees and changes only its own mailboxes' copy of a message that is in others
  too. A tag goes on every copy, so it can't tag such a message, and on JMAP it
  can't mark it as spam;
- sends, replies and saves drafts only as those mailboxes' addresses: without
  a `from`, it sends as the first allowed account's own address, and a token
  limited to shared mailboxes must name one. The same addresses are the only ones
  it can give as the `from` of `create_event`, and it can't change, delete or
  answer an event whose email would come from another one;
- cannot use the `contacts.read`, `contacts.manage`, `accounts.manage` and
  `settings.manage` tools, which reach every mailbox, even if it holds those
  scopes;
- cannot act on whole conversations (`thread: true`), which can span
  mailboxes.

A refreshed OAuth token keeps the mailboxes the user chose when allowing the
client. Settings > AI access lists each token's and client's mailboxes.

## Managed mode: tokens from a trusted issuer

In managed mode Gofer can also trust the access tokens of one other service
that already knows its users, such as an assistant that hosts Gofer for the
people it serves. Gofer's own tokens and apps keep working for the people the
AI access policy allows. Set:

| Variable | |
| --- | --- |
| `GOFER_MCP_ISSUER` | The issuer, exactly as its tokens' `iss` claim says it. Unset, Gofer takes only its own tokens. |
| `GOFER_MCP_JWKS_URL` | Where the issuer publishes its signing keys (a JWKS). Required with `GOFER_MCP_ISSUER`. |
| `GOFER_MCP_AUDIENCES` | The addresses the issuer's clients reach the MCP server at, separated by commas, such as `http://gofer:8090/mcp,http://127.0.0.1:8097/mcp`. A token's `aud` must name one of them; a trailing `/` does not matter. Required with `GOFER_MCP_ISSUER`. |

A token is accepted when it is signed with EdDSA by one of the issuer's keys,
comes from that issuer, has not expired, names one of the audiences, and holds
the `mcp:tools` scope. Its subject (`sub`), which must be a UUID, is the Gofer
user: the first token for a subject creates a regular user with that ID, never
an administrator. A token for a user an administrator has disabled or is
deleting is refused, and no new user takes its place. The token reaches all of
its user's mailboxes, and the issuer decides who gets a token, so the AI access
policy does not apply to it.

Gofer fetches the keys on the first token and again when a token names a key it
has not seen, so it can start before the issuer and follows the issuer's key
changes. `/.well-known/oauth-protected-resource/mcp` names the issuer as an
authorization server after Gofer's own, with the `mcp:tools` scope.

When `GOFER_BASE_URL` has a path (docs/setup.md), the MCP endpoint and its
metadata stay at the root of its host name: `http://127.0.0.1:8097/MailClient`
still serves MCP at `http://127.0.0.1:8097/mcp`, and that is the audience tokens
name.

For example, an assistant running as the `assistant` service next to Gofer's
`gofer` service on one Docker network, with Gofer's port published on the
machine's loopback as 8097, reaches Gofer at `http://gofer:8090/mcp`, and
people open it at `http://127.0.0.1:8097`:

```yaml
GOFER_AUTH_MODE: managed
GOFER_ADDR: 0.0.0.0:8090
GOFER_BASE_URL: http://127.0.0.1:8097
# The assistant's name for Gofer passes the host check (docs/setup.md).
GOFER_TRUSTED_HOSTS: gofer:8090
GOFER_MCP_ISSUER: http://127.0.0.1:9080
GOFER_MCP_JWKS_URL: http://assistant:9080/oauth/jwks
GOFER_MCP_AUDIENCES: http://127.0.0.1:8097/mcp,http://gofer:8090/mcp
```

### Signed in by the issuer's proxy

When the same service also fronts Gofer's web pages through its own proxy,
which already knows who is signed in, Gofer can take the person from it instead
of asking them to sign in again. Set:

| Variable | |
| --- | --- |
| `GOFER_EDGE_IDENTITY_HEADER` | The request header the proxy puts the person's token in, such as `X-Aura-Identity`. Needs managed mode and `GOFER_MCP_ISSUER`. |
| `GOFER_EDGE_IDENTITY_AUDIENCE` | The audience those tokens name, such as `http://gofer:8090/MailClient/edge`. Required with the header. |

The proxy sends, with every request, one token from the trusted issuer, checked
as an MCP token is, except that its `aud` must be this audience and nothing
else, so a token made for the MCP server never signs a browser in. Its subject
is the Gofer user, created on first sight. Gofer then opens a session for that
user, or moves the browser's session to them when its cookie names someone
else, signing that other person's session out, and counts the sign-in as
recent, so the Security page asks for no password the person never had. If
the person's policy or their own second factor requires more than one step,
Gofer opens no new session for them. An event stream ends when its token
expires, so the browser reconnects through the proxy, which asks again who is
signed in.

The proxy must remove any copy of the header the browser sent before adding its
own. Every request without the header is refused, except:

- `/mcp`, its metadata and `/healthz`, which carry their own credentials;
- `GET` and `HEAD` on `/api/message-file/`, the signed links of a message's
  images and attachments, which name their owner, session and expiry and are
  loaded from the message frame without the cookie (the proxy should let them
  through without asking who is signed in);
- requests to this machine's own names (`localhost`, `127.0.0.1`, `[::1]`) on
  any port, which keep Gofer's own sign-in, for the administrator reaching the
  published port through an SSH tunnel;
- the two instance routes below, which take the host's shared secret.

The proxy may be reached at several addresses, such as an IP address and a
tunnel's host name. Gofer takes its public address from the request: the
scheme of `GOFER_BASE_URL` with the request's `Host`, or `http://` on this
machine's own names. A browser's `Origin` and `Referer` must be that address,
and links and Google's relay state are built from it. A request with the
header is accepted on any well-formed host; one without it on a host outside
`GOFER_TRUSTED_HOSTS` and this machine's names is refused, so a page that
points another name at Gofer gets nothing, because the proxy gives it no token.

### Provider apps and people from the host

The service that fronts Gofer can hand it the OAuth clients it already has, so
nobody links them again, and delete a person it no longer serves. Set
`GOFER_ADMIN_SECRET` to a long random value the service also knows; without it
the routes answer 404. Each request carries it in `X-Gofer-Admin-Secret`, and
the proxy in front of the browser must answer 404 for `/MailClient/instance/`.

- `PUT /instance/providers/{google|microsoft365|outlook.com}` with
  `{"client_id","client_secret","tenant"}` stores the client sealed; the next
  sign-in and refresh use it. The Microsoft clients refresh the accounts
  moved in with them earlier: an Outlook account connected in Gofer uses
  Gofer's own.
- `DELETE /instance/users/{subject}` deletes the person the edge issuer names
  by `subject`, as an administrator's deletion does: they are signed out and
  disabled at once, and their mailboxes, store and sealed credentials are
  removed after the answer, resuming after a restart. Nothing at the
  providers changes. The subject is remembered, so it is never made
  again. It answers 202 `{"status":"deleting"}` once the deletion is under
  way (again while it runs), 200 `{"status":"absent"}` when no user has the
  subject, 400 `invalid-subject` for a subject that is not a lowercase UUID,
  409 `not-deletable` for an administrator or the person who set Gofer up,
  and 503 `deletion-unavailable` when it could not start; retry those.

A credential remembers the client that issued it. When the client changes, the
account asks to be linked again instead of refreshing with a token another
client issued.

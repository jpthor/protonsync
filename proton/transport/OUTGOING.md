# Native drafts, delivery and attachments

The authenticated Blood owner accepts `save_draft` and `send_email`
independently. Both require mail access and an exact match against the
owner's approved `senders` array, in addition to the worker's own permissions.
The selected account address must be active, allowed to send and have an
active primary key. The access grants are `draft` and `send`, respectively.
A send necessarily creates an intermediate encrypted draft. A draft grant
alone never permits delivery. Confirm the actual recipients, sender, message
and every file with the owner before sending.

## Compose and edit

For `save_draft`, `send_email` and `schedule_email`, use `recipients` for To
and optional arrays `cc` and `bcc` for copies. Include at least one To
recipient. Duplicates across any of the three lists are rejected. Review
all three lists before delivery. Only the explicit address lists feed the
delivery packages. Reply-all never derives blind copies from the source.

The default body format is `text/plain`. To supply approved HTML, use
`mime_type` set to `text/html`. The owner encrypts the supplied markup
as-is. Review URLs and remote images in the source. Text forwarding and
calendar invitations remain plain text. Reading a message returns its text
projection. Continue long reads with the returned `next_offset` as `offset`.

To replace a draft, obtain a current handle in Drafts and use
`read_email` with `folder` set to `Drafts`. Read all pages and check that
`draft_etag` is present. Call `save_draft` with that tag, the handle as
`draft_id`, the same folder and sender, and the complete replacement
subject, body and address lists. This requires content and draft access.
Only plain drafts without attachments, Bcc, scheduled delivery or parent
references qualify. The owner rechecks the snapshot immediately before
[updating the draft](https://github.com/ProtonMail/WebClients/blob/main/packages/shared/lib/api/messages.ts#L134-L138).
Avoid simultaneous edits on other devices. Re-read after submitting and
use the new handle if present.

## Scheduled delivery and reply-all

Both the worker and the owner must grant `send` and `schedule` for
`schedule_email`. The owner needs current IANA time zone data from
the host (`tzdata` on Linux). Supply a whole-second RFC 3339 `send_at`
with an explicit offset and a matching IANA `timezone`. The owner gets
the current time and zone offset locally. Blood verifies that the date,
offset and time agree, and requires at least 60 seconds of lead time
at preview, draft creation and submission.

`reply_all` requires `send` and `content`. It uses the same review for
immediate replies. Adding both time fields also requires `schedule`.
Blood resolves the source folder and message handle and expands a single
Reply-To header or the sender, To and Cc. It excludes duplicate and
account addresses and never includes Bcc.

The first request returns a preview without creating a draft. Follow
the approval steps below.
Obtain explicit approval for the exact sender, expanded recipients, subject,
body and delivery time before resubmitting with `confirmation`. One pending
approval per owner covers scheduled mail and reply-all. Another preview
replaces it, each confirmation attempt consumes it, and it expires after
five minutes or when the owner process exits. A changed source audience
or requested time requires a fresh approval.

Blood attaches the reviewed Unix timestamp as `DeliveryTime` to the signed
message's final submission. Proton handles the delayed delivery. A successful
submission does not guarantee delivery. Check the scheduled message in
Proton before considering a retry. Removing permission cannot cancel
previous submissions.

For one of the last 100 active receipts in the current owner process,
use `cancel_scheduled_email` with the same `sender` and the returned
`cancellation_handle`. Review the subject and time, obtain approval, then
resubmit with `confirmation`. The receipt is consumed before the
[cancellation request](https://github.com/ProtonMail/WebClients/blob/main/packages/shared/lib/api/messages.ts#L236-L239).
An acknowledgement cannot recall mail already delivered. Check Proton
after submission, for a missing receipt or if delivery time is near.

## Message path

The owner accepts one to 25 distinct bare recipient addresses. The subject
is limited to 400 characters, and the UTF-8 body to 100,000 bytes. The
owner checks source folder, handle and blocked sender for replies and
forwards. Those operations require `content`. Text forwards stop at 12,000
characters. A message forward creates a fresh MIME message using a fixed
header list, projected plain text and approved attachments. The result is
a reconstruction. Original raw MIME bytes, HTML, BCC and transport headers
are excluded.

The signed body is encrypted to the sender for draft storage. Before
submitting a send, Blood looks up each recipient and prepares separate
delivery packages for internal and ordinary external addresses. Internal
recipients require a usable public key. Their package contains wrapped
session keys. Only an explicit external classification with an empty key
list allows ordinary delivery, where Proton needs clear session keys to
deliver the message. Lookup failures abort the send. Public keys come from
the authenticated provider response. There is no independent key-transparency
verification in this implementation.

## File boundaries

* Reading and downloading a numbered attachment requires `attachments`.
  This permission alone grants no access to the message body. The owner checks the source message and decrypts the
  selected data packet with its address key. Text reads accept UTF-8 plain
  text, CSV or calendar content with a 12,000-character page size. For more
  text, pass the returned `next_offset` as `offset`.
  Binary downloads return base64 and a SHA-256 digest.
* Saving to Drive additionally requires an approved Drive root and
  `upload` permission. Attaching reviewed Drive files requires `download`
  and a SHA-256 match for every requested path. Up to ten paths are
  supported. For drafts, sending, scheduling and reply-all, supply `files`
  as a map of Drive paths to reviewed SHA-256 digests. Optional
  `attachment_names` maps those same paths to outgoing filenames without
  renaming the original. Unsafe MIME types fall back to generic binary.
  Forwarding an EML with attachments also requires the
  attachment grant. Calendar attachments accept METHOD:REPLY only.
* The attachment download limit is 5 MiB. Each outbound message has a
  combined budget of 5 MiB counting the UTF-8 body and base64-encoded
  files. Uploads are separately encrypted and signed. The owner uploads
  encrypted packets over bounded multipart HTTPS.

A failed upload or delivery can leave a draft or an uncertain remote
outcome. The owner never retries those writes. Inspect the account through
the authorized workflow before retrying. Real provider interoperability,
recipient classifications and MIME behavior still need owner validation.

## Offline checks

`tests/check_auth.sh` builds the real binary and the isolated mock owner,
then exercises the mock owner. The outgoing tests use generated ephemeral
OpenPGP keys and synthetic messages. Only the mock transport accepts
`VM_MAIL_CAPTURE=1` and writes synthetic request files in its temporary
fixture directory. No live account or SMTP server participates.

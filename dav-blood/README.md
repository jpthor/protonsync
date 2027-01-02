# Blood DAV gateway

The native server runs without Python on IPv4 loopback. Its two launch modes
are mutually exclusive. Configured mode reads records through an authenticated
owner socket. Synthetic mode serves in-memory fixtures. Only synthetic records
have been tested.

## Build and run the synthetic mode

With Blood 0.0.27 on PATH, from the repository root run

```sh
(cd dav-blood && blood check && blood test --release && blood test --asan && blood test --seeds 2000 && blood build --release -o davpilot)
PROTONSYNC_DAV_BLOOD_BIN="$PWD/dav-blood/davpilot" go test -count=1 dav-blood/gateway_test.go dav-blood/memory_test.go
PROTONSYNC_DAV_SYNTHETIC=1 dav-blood/davpilot
```

The first stdout line is the chosen TCP port. Connect to 127.0.0.1 over HTTP.
Basic authentication uses the public username `protonsync` and a public fixture
password from this table. Never use real credentials or personal data.
The principal is `/protonsync/`. Stop with Ctrl-C. The server also exits after
1,024 connections and discards its in-memory store.

| Collection | Read fixture | Writable fixture |
| --- | --- | --- |
| /protonsync/contacts/ | fixture-contacts | fixture-write-contacts |
| /protonsync/default/ | fixture-calendar | fixture-write-calendar |
| Both | fixture-all | fixture-write |

## Synthetic owner snapshot

The optional startup snapshot reads the same synthetic records from the
Blood owner socket. Set `PROTONSYNC_DAV_OWNER_FIXTURE_DIR` on the DAV process to
the fixture owner's `PROTONSYNC_OWNER_FIXTURE_DIR`. Use a fresh
`/tmp/protonsync-dav-XXXXXX` directory with mode 0700. The owner must run in
`PROTONSYNC_OWNER_FIXTURE_SCOPE=full` mode. The server checks directory
and socket type, owner UID, permissions and Unix peer identity. It verifies
the fixed account and calendar pins, resolves the two opaque resource handles
through the fixture protocol and checks each body and digest against the
known synthetic records. Any discrepancy aborts startup before listening.
All scopes are read-only in this mode. No HTTP input reaches the socket.

## Configured gateway

A private launcher sets `PROTONSYNC_DAV_CONFIG_DIR` to an absolute directory
owned by the DAV process user with mode 0700. Keep all parent directories
trusted. The server opens `config.json` relative to that directory, rejects
symlinks and checks that the file is regular, owner-only (0400 or 0600), has
one link and contains at most 64 KiB. No secrets belong on command lines.
The directory and file must be supplied by the owner. The gateway neither
performs login nor opens account session files. It runs until stopped and
announces its loopback port on stdout. A supervised TLS endpoint with
authentication rate limits is needed before allowing outside clients.

Family socket activation sets `PROTONSYNC_DAV_ACTIVATED=1` and may start
before enrollment writes `config.json`. While that file is genuinely
absent, the activated gateway answers each request with `401` and
`WWW-Authenticate: Basic realm="ProtonSync"`, stays up for the whole
pending lifetime, and does not trip the service start limit. After
enrollment it loads the private configuration and serves authenticated
DAV without a manual restart. Invalid, malformed, symlinked or otherwise
unsafe configuration still exits with status 3. Startup writes one fixed
`dav-startup:` category, including `enrollment=pending`, and never logs
credentials or file contents.
The gateway throttles all devices for the remainder of a minute-long
window after 60 failed credential attempts. Empty challenges do not count.

The configuration has nine required fields and an optional `calendars` array.

| JSON field | Owner-supplied value |
| --- | --- |
| `socket` | Absolute path to the trusted owner socket |
| `uid` | Nonzero numeric UID expected from the Unix peer |
| `token` | 64-character private owner IPC token |
| `address` | Account address for contact account checks |
| `account_identity` | Pinned account fingerprint, 64 lowercase hexadecimal digits |
| `calendar_identity` | Pinned default calendar fingerprint in the same format |
| `start`, `end` | Increasing UTC timestamps in YYYYMMDDThhmmssZ form within the owner's supported calendar window, at most 31 days |
| `devices` | Up to 128 unique records containing `authorization_sha256` and `scope` |

### Multiple calendars

The original nine-field configuration remains valid. To mount additional
owner-approved calendars, add an optional `calendars` array of at most 32
entries. Each entry has a canonical alias (`default`, `calendar-1`,
`calendar-2` and so on), the unique owner-issued calendar identity,
a display title and a six-digit RGB color. A `default` entry customizes
the original calendar and must match `calendar_identity`. For example,
replace the identity placeholder with the verified 64-digit pin.

```json
{"alias":"calendar-2","identity":"REPLACE_WITH_VERIFIED_PIN","title":"Work","color":"417BC6"}
```

Add `calendar_identities` to a calendar-enabled device to specify its
nonempty list of allowed pins. Include the default pin explicitly to
keep access to it. A device without this field retains only its original
default calendar access. Contacts-only devices cannot select calendars.

#### Optional calendar URL slugs

After enrollment, the owner can create `calendar-slugs.json` beside the
member's DAV `config.json`. Use the same owner, mode 0600, and an atomic
rename. Replace the keys below with the verified calendar identities
from that member's mounts. Leave aliases, account settings and grants intact.

```json
{
  "FIRST_CALENDAR_IDENTITY": "personal-calendar",
  "SECOND_CALENDAR_IDENTITY": "work-calendar"
}
```

Use up to 32 unique lowercase ASCII slugs of 1–64 letters or digits with
optional single hyphens between words. The names `contacts`, `default` and
the prefix `calendar-` are reserved. Never reuse a slug for another calendar
while a client could still have that URL saved.

On the next authenticated depth-1 PROPFIND at `/protonsync/`, check that
each granted collection appears once with its new path and original title.
Existing paths continue to work. A phone may need to refresh its calendar
list to see the new URLs. An absent or invalid file restores the internal
URLs for discovery. Clients using a removed slug will need to rediscover.

The gateway filters principal discovery, checks visibility before socket
access, sends the selected identity for each operation and checks the
alias-to-identity mapping before and after inventory. Multiget and sync
tokens never span collections. Changes to device grants take effect on
the next request. Changing mounts requires a restart.

Each device entry holds the lowercase hexadecimal SHA-256 of the exact
HTTP Authorization value, including the `Basic ` prefix. Use a unique
high-entropy device secret (32 random bytes encoded as base64url or longer).
No public fixture credentials are accepted in this mode. The scopes
`contacts`, `calendar` and `all` are read-only. Four additional scopes
allow contact or calendar mutations as described below. Atomically replace the file to update or
revoke devices. An empty list disables all access. Changing owner or window
settings requires a restart. See the synthetic configuration in
[the HTTP tests](https://github.com/jpthor/protonsync/blob/a8c6253/proton/crypto/calendar_override_test.go) for a complete example.

Each authorized collection request checks only its own collection.
The gateway checks the peer UID before sending a token and checks the
device configuration again before returning records. The authenticated
owner accepts an expected account pin and address and returns the contact
snapshot with its pin in one socket round trip. Calendar scans and older
fixture owners use separate pin checks before and after the scan.
The gateway bounds a complete scan to 30 seconds. The native owner supports
up to 16,384 contacts and 64 MiB of card bodies. Snapshot replies hand off
up to 1,000 cards or 1 MiB of card bodies at a time. Large records and
in-progress scans can produce smaller batches. Phones choose how many
resources to request.
Explicitly date-bounded calendars are limited to 128 events and 1 MiB of bodies.
The family mode below uses a separate inventory covering all dates.
A complete contact index defines membership. Bulk exports provide the cards,
and individual reads recover omitted records such as phone-only contacts.
A duplicate UID is read-only until resolved. The gateway prefers the
previous representation when it remains present in the current scan. Unsupported or incomplete scans
fail with 503. Failed scans never serve old data. Device-visible names
default to UID hashes.

For repeated CardDAV `addressbook-query` reports, the gateway keeps one
successful response of at most 16 MiB in memory per account. Reuse requires
the same device, permissions, configuration, depth, query bytes and sync
checkpoint. The gateway checks the owner over the private socket on every
request. Identical full query replies expire five seconds after scan start.

For CardDAV multigets, the owner can confirm a complete inventory for
five minutes from completion. Hits cannot renew that window. A phone
downloading small batches may see a remote edit up to five minutes late.
A normal sync-token REPORT requests a new scan. Each multiget checks
its device, grant, current configuration, owner confirmation and exact
checkpoint before rendering only the requested hrefs. The owner can
deliver an already decrypted export in consecutive bounded slices tied
to one delivery ID. These slices share a checkpoint reconciliation.
Incomplete provider exports continue at the existing paced rate.
Local contact mutations, a new scan, account changes and failed scans
invalidate reuse. The gateway never writes response bodies to disk.
When the five-second query window ends, the gateway releases the rendered
reply even if the process is idle. Health reports sanitized `cache_bytes`
and `report_bytes` counts without record bodies.

The configuration directory must be writable. Only one gateway can hold
`sync.lock`. Private, atomically replaced `sync-*.json` files (up to 16 MiB
each) keep resource paths, UID hashes, ETags and 32 recent collection
revisions across restarts. A journal exceeding 8,192 changes resets the
sync token to force a full sync. Private `health.json` records the current
process marker, scan status, conflicts and recent write error codes.
It omits record contents and stores only hashed resource identifiers. Treat these files as sensitive. Client filenames
may reveal personal data. An invalid checkpoint blocks its collection.
Restore a trusted backup while the gateway is stopped. Removing a checkpoint
resets the collection's sync history and client filename mappings.

Clients may create up to 1,024 custom UID-to-filename mappings per collection.
Use ASCII letters, digits, dots, underscores and hyphens, at most 255 bytes
including the extension. A leading dot is forbidden. A 64-digit lowercase
hexadecimal stem is reserved for the matching SHA-256 of the unfolded UID.
Mappings survive deletion to prevent filename reuse by a different UID.

### Owner commands

First follow [private DAV preparation](../proton/ENROLLMENT.md#prepare-a-dav-device).
The owner exports `candidate.json` with `--dav-candidate` while its
service is stopped. Start that service before enrolling the gateway.

Run the installed `protonsync-dav-blood` as the gateway owner with
`PROTONSYNC_DAV_CONFIG_DIR` set. In the source build the executable is `davpilot`.
The following commands use the native JSON configuration above.

- `enroll` installs a private `candidate.json` as the initial `config.json`.
  It requires an already enrolled native owner, an empty devices array
  and matching contact, account and calendar pins. It refuses to replace
  existing configuration. Use `enroll --contacts-only` for a plan with
  an empty calendar list.
- `check` validates the private configuration offline. `serve` runs the
  configured gateway. Omitting the command still starts the gateway.
- `pair phone https://dav.example.invalid` adds a unique device with
  read-only contacts access and prints its credentials once to the owner's
  controlling terminal. Use `--qr` for a five-minute DAVx⁵ setup URI.
  Keep both the URI and password private.
- `add-device pixel --url https://dav.example.invalid --account member@example.invalid --android`
  adds one extra labelled device after enrollment. It copies the existing
  phone scope and calendar pins, keeps every current credential and journal,
  and prints a one-time DAVx⁵ login QR plus the URL, username and password
  to the controlling terminal. Use `--iphone` to print credentials for
  manual iPhone setup. The `--account` value must match the enrolled
  address. Repeated labels, a missing enrollment, a redirected terminal
  or another account are refused. Revoke and add the device again if
  credential display fails.
- `--scope` accepts one of the documented scopes. `--contacts-only` selects
  contacts. Repeat `--calendar ALIAS` to choose exact mounted calendars.
  Selecting aliases without a scope enables read-only contacts and those
  calendars. Calendar-enabled scopes without aliases use the default only.
- `devices` lists labels and scopes. `revoke phone` removes the exact
  labelled grant for subsequent requests. Use 1–48 lowercase letters,
  digits, hyphens or underscores starting with a letter. Existing unlabelled
  grants remain valid. Assign each a unique `label` in the configuration
  before revoking by name. Revoke and pair again if credential display fails.

The native command also accepts these management flags.

- `--status` reports the local worker lock and device count. `--health`
  returns bounded per-collection counts, phases and timestamps from the
  current instance, including retry timestamps. A restart invalidates the old report until the next
  collection scan. `--report-health MARKER` also checks the supplied
  `X-ProtonSync-DAV` instance marker.
- `--pair LABEL --url HTTPS_ORIGIN` selects QR pairing. Use `--password`
  for direct credentials, `--username NAME` for a custom Basic username,
  or `--with-calendar` for the configured calendars. A matching
  `browser.json` can supply the DAV origin when `--url` is omitted.
- `--device-calendars LABEL` grants the currently mounted calendar pins
  to a named read-only device. Confirm the intended device and each
  calendar first. `--device-contacts-only LABEL` removes calendar
  access from a read-only contact device. Both preserve the credential
  and refuse to change write grants. `--revoke LABEL` removes the grant.

### Standalone family server

The same binary also accepts the standalone TOML layout. Leave
`PROTONSYNC_DAV_CONFIG_DIR`, `PROTONSYNC_DAV_PORT` and fixture variables unset.
Use an absolute TOML path owned by a trusted account with group and
other writes disabled. Use a private state root with mode 0700.
A [sample configuration](deploy/example.toml) shows two accounts.

```sh
protonsync-dav-blood --config /etc/protonsync-dav/config.toml check
protonsync-dav-blood --config /etc/protonsync-dav/config.toml --state /var/lib/protonsync-dav enroll alex
protonsync-dav-blood --config /etc/protonsync-dav/config.toml --state /var/lib/protonsync-dav pair alex phone --qr
protonsync-dav-blood --config /etc/protonsync-dav/config.toml --state /var/lib/protonsync-dav serve
protonsync-dav-blood --config /etc/protonsync-dav/config.toml --state /var/lib/protonsync-dav health alex
protonsync-dav-blood --config /etc/protonsync-dav/config.toml --state /var/lib/protonsync-dav status alex
```

Run `health` and `status` for one configured account as the service user, not
as root. `health` returns only the sanitized collection summary from the current
running instance. It fails if that server is stopped or the report is stale.
`status` reports whether the account worker is running and its configured device
count. Neither command contacts Proton or starts a sync.

The parser accepts the documented top-level keys, `[users.LABEL]` tables,
inline calendar arrays and the optional `[invitations]` table. Other TOML
syntax can fail validation. Use 1–16 users, up to eight named calendars
per user and distinct lowercase HTTPS origins for DAV and browser setup.
`check` validates the TOML offline. It does not establish that any account
is enrolled. With no matching enrolled accounts, `serve` exits with status 3
and neither the DAV listener nor the browser setup site starts. Keep the
existing service running until native enrollment is complete. Verify the
new server on a separate loopback port before switching the proxy.

Each user needs a separate 0700 subdirectory of the state root, named by
their label. If a user already has a native MCP owner on this host, the
gateway can reuse that account's existing session under the same login UID.
Follow [Prepare a DAV device](../proton/ENROLLMENT.md#prepare-a-dav-device)
with the existing owner and the new label directory as `PROTONSYNC_DAV_CONFIG_DIR`.
Stop the shared owner for candidate generation and restart it in normal
shared mode before enrollment. This interrupts MCP briefly. No second
login or dedicated unit is needed for that account. The gateway runs with
the owner's local privileges in this arrangement. Use it only within the
same trust boundary. Never copy a session or grant another user access
to the owner's socket.

For other accounts use [dedicated DAV-only owners](../proton/ENROLLMENT.md#dedicated-dav-only-owners-for-a-family).
Export each owner's pinned `candidate.json` into its gateway state directory and run
`enroll LABEL`. The exact address, titles, colors and alias order must match
the TOML. The first calendar uses `default`, followed by `calendar-2` and
so on. The gateway does not import old plaintext account sessions or device
passwords. Re-enroll through the native owner and pair each phone again.
Check which contacts and calendars the owner approved before pairing.

`pair LABEL DEVICE` uses the TOML origin and read-only access to contacts
and all declared calendars. Add `--contacts-only` or `--qr` as needed.
Use `devices LABEL` to review labels and `revoke LABEL DEVICE` to remove
a grant. For browser setup, install a matching `browser.json` for each
participating user and run `approve LABEL`. Restart after changing the
tenant list or pin configuration. Device-only changes are reloaded.
The gateway skips unavailable configurations on startup and refuses
ambiguous credentials, duplicate account identities and unknown hosts.
Preserve the original host through the TLS proxy.

`max_parallel` is an upper bound, not a guarantee of simultaneous requests.
For contacts-only entries, enrollment checks the address and account
identity without accessing the calendar service. A native configuration
still needs its separate 64-digit calendar pin field. Leave the
`calendars` array empty and issue only contacts grants for these entries.

For opt-in [family invitations](../proton/transport/FAMILY.md), declare the
approved sender and exact public verification key under `[invitations]`.
Run `export-invitations 5241` with the same `--config` and `--state`
options to create `family.json` in the state root. Choose an unused
receiver port distinct from the gateway port. The command refuses to
replace an existing policy. Run the registration receiver separately
with that state root as `PROTONSYNC_DAV_FAMILY_DIR`. After verifying a new
pending label, the administrator must add its matching user declaration,
provision its private native owner configuration and restart the gateway.

### Private browser approval

The gateway owner can opt into browser pairing by adding a 0600
`browser.json` next to `config.json`. Choose two distinct lowercase HTTPS
origins. An invalid browser configuration disables request handling.
Example values are placeholders.

```json
{"auth":"https://setup.example.invalid","dav":"https://dav.example.invalid"}
```

Route both sites through a trusted TLS proxy to the same gateway. Preserve
Host and Origin. On the setup site publish only GET `/`, GET `/setup`, GET `/setup.css`,
POST `/begin` and POST `/device`. If using [family invitations](../proton/transport/FAMILY.md),
route POST `/family/join` separately to the registration receiver. Keep
headers, body data, query strings and ticket paths out of logs. Apply rate
limits. Keep the gateway bound to loopback. The four setup endpoints
share a separate 60-request limit per minute, independent of DAV authentication.

1. Open the trusted setup site in a private browser. Start setup and leave
   the browser open. The site never asks for a Proton password.
2. As the gateway owner, run `protonsync-dav-blood approve` privately. Check
   the account and host, then enter the reference shown in **your own**
   browser. Never use a reference supplied by someone else.
3. Return to the same browser and check approval. Within 15 minutes, choose
   a unique device label and optional calendars. Each approval authorizes
   one read-only device. Connect within five minutes. An interrupted setup
   may require revoking the device and obtaining another approval.

The gateway renders Android setup codes and terminal QR codes for
`pair --qr` directly in Blood. No helper process receives the ticket.
Treat the code and its DAVx⁵ URI as private until they expire.

### One-time DAVx⁵ setup

An owner-only launcher can run `PROTONSYNC_DAV_ISSUE_TICKET=1 davpilot` separately
from the server and capture its private JSON output. The result contains
`ticket`, `ticket_sha256` and `expires` (Unix seconds). Never log this
output or pairing URLs. Add the hash and expiry to a device entry in
place of `authorization_sha256`, together with a `username` (1–48 ASCII
letters, digits, hyphens or underscores), an HTTPS `origin` without a
trailing slash, the approved `scope` and any applicable calendar pins.

Within five minutes, the device may redeem `/pair/<ticket>.json` once
with GET. Its DAVx⁵ profile contains a fresh password. First authenticated
use must follow within five minutes of redemption. Keep the device entry
including the original expiry for continued use. Delete it to revoke access
and generate a new ticket to re-pair. Preserve the private `device-*.json`
files alongside the configuration to prevent replay across restarts.
An interruption after redemption may require revoking the grant and
repeating pairing. Only exercise this flow on a trusted test setup.

On a full snapshot the native owner reads the contact index. It can
reuse rendered vCards for up to 30 minutes when the indexed revision
or complete source response matches. Hits do not extend that expiry.
Only the owner confirmations described above can skip the index.
The next successful snapshot replaces the set. Rebinding the account clears it.
When the owner is idle it releases expired decrypted cards, completed
delivery slices and calendar export records. Missing, invalid or changed
records encountered during a scan cannot fall back to an old vCard.

Inventory reads follow the [Proton web client defaults](https://github.com/ProtonMail/WebClients/blob/main/packages/shared/lib/api/contacts.ts)
of 1,000 metadata rows and 50 contacts per bulk export page. The account
process spaces contact inventory requests at least 250 ms apart and yields
between groups of pages when another client is waiting. A 429 on a contact
or calendar fetch pauses both services' provider reads in that process for
the indicated delay (up to a day, with 60 seconds for an absent or zero
delay). Avoid restarting the owner during cooldown. Separate accounts
on one IP can still encounter upstream limits. Stagger initial imports.

### Opt-in contact mutations

Configured mutations require both a device scope and an authenticated
owner policy. The device must have `contacts-write` to read and PUT cards
or `contacts-delete` for those privileges plus DELETE. Neither includes
calendar access. The owner independently requires `contacts` and the
matching `contact_write` or `contact_delete` permission.

Use `/protonsync/contacts/<name>.vcf` with a UID digest or custom stem. Use
`If-None-Match: *` to create, or the exact strong ETag from a fresh GET
in `If-Match` to replace or delete. A replacement keeps the UID. The
gateway rereads the collection and checks device access immediately
before submission. The owner rechecks the UID and content digest. These
checks cannot rule out a concurrent change at the provider after the
last read.

Use a single UTF-8 vCard with VERSION 3.0 or 4.0, UID and FN. A phone
contact can omit EMAIL. The editor preserves groups, parameters, telephone
values, labels, structured names and addresses, photos and vendor extensions.
The signed public card contains the version, UID, FN, email addresses and
product identifier. Other fields stay in the signed, encrypted card.
The owner verifies the original signatures and matching UIDs before a
replacement or deletion. It rejects nested cards, ambiguous fields and
quoted-printable soft line breaks. A successful create returns 201. A successful replace
or delete returns 204. Read back the resource to obtain its new ETag.
The gateway sends one mutation and does not retry. On a lost response
or service error, inspect the resource before issuing another write.
Only synthetic peers have exercised this workflow.

### Opt-in calendar mutations

The gateway accepts PUT from a `calendar-write` device and both PUT and
DELETE from a `calendar-delete` device. Each scope grants calendar reads
and excludes contacts. The owner must separately allow `calendar_write`
or `calendar_delete`. The example Caddy proxy continues to reject writes.

Use `/protonsync/<alias>/<name>.ics` with a UID digest or custom stem.
Creation requires `If-None-Match: *` and disables
overwrite. Replacements and deletions require a current strong ETag in
`If-Match`. The owner verifies the calendar and account pins, the opaque
event handle, both signatures and a fresh source digest before an edit.
A provider-side change between the final comparison and submission is
still possible. The gateway never retries a failed write. Read the current
record after a successful or ambiguous submission.

Use a master VEVENT inside VCALENDAR with VERSION 2.0, UID, DTSTAMP,
DTSTART, DTEND and SUMMARY. Use UTC values for timed events or matching
TZID parameters and local times from the [host zone database](../proton/transport/CALENDAR.md).
For an all-day event use `DTSTART;VALUE=DATE:20261224` and an exclusive
end such as `DTEND;VALUE=DATE:20261225`. All-day series use DATE-valued
exclusions. The owner accepts title or description changes while keeping
the original dates. Moving all-day events or converting them to timed
events is refused. A single event must fit
inside the configured window. A series must have an occurrence overlapping
the window. Read the whole series before editing or deleting its master.
LOCATION and DESCRIPTION are optional. The owner adds the organizer from
the approved address and increments the sequence on replacement. The
signed clear section carries the timing and organizer. The signed encrypted
section carries the title, location and description. Edits retain the
original shared key packet. Only events matching this canonical signed
layout are editable.

For Apple Calendar uploads, the gateway accepts a VTIMEZONE matching the
event's IANA zone and resolves the event using the server time zone database.
It keeps CREATED, LAST-MODIFIED, TRANSP, supported STATUS and CLASS values
and simple X-APPLE properties with the encrypted details. Relative DISPLAY
alarms on the master map to personal device notifications. GET returns their
triggers with a generic reminder label. An edit without alarms preserves
existing reminders. To remove the last reminder use Proton Calendar.
Email alarms, invitations, attendee edits and local detached overrides are
unsupported on DAV.

Use RRULE for a series master, for example `FREQ=WEEKLY;BYDAY=MO,TH;COUNT=8`
starting on Monday or Thursday. Signed EXDATE values must denote distinct
occurrences. For a local series, use the same TZID as DTSTART or the
equivalent UTC instant. The owner resolves the offset on each excluded
date. The owner rejects conflicting remote recurrence metadata,
unsigned exclusions and replacements that remove the rule. Replacing the
master changes the entire series, including future occurrences. Deleting
it removes the entire series.

To move or edit one occurrence, follow the master with a VEVENT that
has the same UID, the original UTC start in `RECURRENCE-ID`, and its
own DTSTAMP, DTSTART, DTEND and SUMMARY. Omit the rule on the child.
A maximum of 16 detached instances can accompany a master. The owner
rejects an invalid or excluded original start, duplicate IDs, other UIDs
and `RANGE=THISANDFUTURE`. REPORT matches the replacement interval and
suppresses the original slot. To restore the original instance, remove
the child from the submitted resource. Removing a child also requires
the deletion permission on both device and owner.

The remote listing must include the master and detached records with
their RecurrenceID in the selected window. Each child is separately
signed and encrypted. The owner rechecks the master and visible children
before one batched sync. There is no provider transaction guarantee.
If any entry fails, inspect the current series before deciding how to
recover. Edits and ETags cover the displayed window. Avoid editing a
series with overrides outside that window or moving an instance beyond it.

The MCP worker uses separate owner permissions.
Pinned `read_event` and
`save_event` require `worker_calendar` and `worker_event_edit`. Creation
also requires `worker_event_create`. Pinned `create_event` accepts UTC
bounds and an optional `rrule` with `worker_calendar` and `worker_event_create`.
Pinned `update_event` accepts series text edits using `worker_event_edit`
when no overrides are present. For overrides use `save_event` with the
reviewed master and all visible child components.
For changes to a series schedule, submit the complete reviewed master via
`save_event`. Pinned `delete_event` requires
`worker_event_delete` in addition to the edit permissions. Use the
`read_event` ETag as the reviewed snapshot. The
[calendar tests](https://github.com/jpthor/protonsync/blob/a8c6253/proton/crypto/calendar_override_test.go) exercise these
paths with generated keys and mock HTTP responses only.

## Optional Linux staging templates

Configured mode accepts `PROTONSYNC_DAV_PORT` as an optional nonzero decimal TCP
port from 1 through 65535. Omit it for a kernel-assigned port. Whitespace,
leading zeros, signs, hostnames and out-of-range numbers stop startup.
Binding is always limited to 127.0.0.1. An occupied port fails startup.
Synthetic mode rejects this variable.

The [systemd user service](deploy/protonsync-dav-blood.service) expects a
staged binary at `~/.local/libexec/protonsync-dav-blood` and the private
configuration directory `~/.config/protonsync-dav-blood`. It uses loopback
port 15232. Have the account owner supervise the matching authenticated
owner service separately. The gateway requires its socket for collection
requests. The unit does not perform login or set up accounts.

The optional [Caddy staging site](deploy/Caddyfile) listens only on
127.0.0.1 port 18443 for `dav.example.invalid`. It uses an internal TLS
certificate, disables automatic trust installation, and proxies only read
methods to port 15232. The file is a standalone example with global
settings. Validate it in an isolated Caddy instance. Both the owner token
and device secrets must stay out of proxy configuration. Protect proxy
logs and omit access logging, request dumps, caching and tracing.

These examples are separate from the installer. They do not supply
public DNS, public certificates, device provisioning, abuse controls or
remote writes. The underlying HTTP hop is plaintext on loopback. Do not
expose a configured gateway on an untrusted host or to outside clients.

## Offline verification

The Blood verification model covers all six combinations of client grant,
resource existence and current tag reachable through 42 transitions. A
negative control must detect a stale update. Another model covers all 32
combinations of device grant, presented credential, account binding, scope
and request method through 160 transitions. Generated tests exercise
multiget path isolation, stale deletes after resource recreation,
recurrence selectors, device grants and browser form validation.

## Before and after

| Path | Legacy gateway | Blood gateway |
| --- | --- | --- |
| HTTP | Waitress and Radicale | Loopback TCP, one request per connection |
| Identity | Enrolled devices and per-device grants | Reloadable per-device grants, one-use DAVx⁵ tickets, browser approvals and isolated tenants |
| Discovery | DAV principal and collections | OPTIONS, redirects, PROPFIND at depth 0 and 1 |
| Read | Proton-backed records | GET, HEAD and conditional GET via authenticated owner or synthetic store |
| Reports | Calendar and address book reports | Scoped queries, UTC event ranges and multiget for both collections |
| Sync | Snapshot history | Per-collection tokens and a journal of the last 32 revisions |
| Writes | Reviewed remote updates and optional deletion | Opt-in contact and solo event mutations and isolated in-memory fixture writes |

In the writable synthetic store only, create a new href with `If-None-Match: *`. Replace or delete using the exact
strong `If-Match` tag. Changing a UID, duplicating a UID within a collection
or sending a stale tag fails. GET preserves original resource bytes. An
empty sync token returns all resources. A subsequent level-1 sync returns
changes since that token, including 404 rows for deleted resources.
Old, foreign or invalid tokens require an initial sync.

## Limits

The configured loopback and enrolled socket-activated gateways each have
four HTTP workers and allow up to three independent collection scans.
A family service stays up during requests and while any collection is
loading, syncing, or retrying with unfinished pages. The 15-minute idle
countdown starts only after every collection is ready, or after a bounded
failure backoff with no progress. Client traffic then renews that timer.
Failed retries without progress do not keep an unused service running
indefinitely. The standalone server also enforces the lower
limit when `max_parallel` is below three. Up to two calendar REPORT or Depth 1
PROPFIND requests can wait for an active scan of the same account and
calendar. Contact REPORT, Depth 1 PROPFIND, GET and HEAD readers can also
join the active scan for their own address book, bounded by the four HTTP
workers. They wait up to 15 seconds, then recheck access and validate
the published inventory with the owner. The combined wait and owner
budget is 25 seconds. If the scan fails, waiting reads respect its
cooldown. Excess requests and other conflicting scans can return 503
with `Retry-After`.
Collection OPTIONS requests never require an owner scan. During a scan,
depth-zero PROPFIND requests for authorized collections on the same account
can still discover static properties without waiting for the owner. Calendar
collections scan independently of a large contact export. After the first
contact batch is cached, CardDAV publishes those records with an advancing
sync token and withholds deletions until the full scan completes. A contact
chunk that made forward progress resumes immediately. After a restart,
the gateway rebuilds contact bodies in memory from successive batches.
It preserves the existing checkpoint and returns 503 with a one-second
retry interval until the owner confirms the final membership. This also
protects phones from replaying incorrect deletions recorded by older builds.
For calendar failures, the health error identifies the failing step.
`calendar_identity` is the initial identity check, `calendar_list` is event
listing, `calendar_event` is reading or rendering an event, and
`calendar_recheck` is the final identity check. A `_timeout` suffix means
the gateway exhausted its owner budget at that step (normally 30 seconds). This includes
time spent waiting for the account process.
The HTTP read and write deadlines are five seconds each. Headers are
limited to 16 KiB. REPORT bodies are limited to 320 KiB and other bodies
to 64 KiB. The synthetic store accepts up to
128 resources across both collections and 1 MiB per collection. The
parser accepts a subset of HTTP, XML, vCard and iCalendar. It rejects
chunked requests, DTDs, XML entities, scheduling and unsupported nested
calendar components. Calendar resources support a UTC master with detached UTC
overrides, local-zone masters and all-day events.
Daily, weekly, monthly and yearly rules support INTERVAL, COUNT or
inclusive UNTIL, and up to 128 matching-type EXDATE values. Daily and weekly
BYDAY lists must include the start weekday. Weekly rules honor WKST,
which defaults to Monday. Monthly and yearly rules support BYMONTH,
BYMONTHDAY, weekday lists, ordinal weekdays and bounded BYSETPOS.
Yearly ordinal weekdays require BYMONTH. Yearly BYSETPOS requires a
single selected month. A month without the selected day is skipped.
Time-range queries test occurrences and return the original series by
default. For supported local times, the server resolves each occurrence
through the host's IANA time zone database.
For series that begin before the configured window the remote listing
must include RRule. Range overrides, unsupported BY filters and RDATE
remain unavailable.

PROPFIND supports named properties, `propname`, `allprop` and `include`.
The home and depth-zero collection views use the last complete in-memory
checkpoint for sync-token, getctag and collection ETag after checking the
device grant, configuration and collection identity. The normal window is
60 seconds. During contention or home discovery a committed token can
be shown for up to 15 minutes. Home discovery queues a refresh after 60
seconds. Polling never extends the age of a checkpoint. Calendar reads
within 60 seconds can reuse event bodies after a live owner identity and
generation check and a journal check. Owner writes and restarts change the
generation. External edits may take another poll to appear.
Unscanned collections report unavailable change tokens in a 503 property
status. REPORT supports address book and VEVENT property and parameter
filters, text and absence tests, CardDAV `anyof` and `allof`, partial field
selection and up to 1,000 direct-child multiget hrefs. Partial responses keep
the stored vCard version. For recurring calendars, [CalDAV expansion](https://www.rfc-editor.org/rfc/rfc4791.html#section-9.6.5)
uses a bounded UTC window, applies exceptions and detached instances, and
preserves the original resource ETag. The limits are 4,096 ordinary
occurrences and 8 MiB of expanded data per resource. Unsupported predicates
and cross-collection hrefs fail. OPTIONS advertises `calendar-access`
and `addressbook` according to the authorized collections.

Production use still requires a supervised TLS endpoint and validation
with target phones and live accounts. Synthetic checks cannot establish
provider interoperability or full DAV conformance. Keep the gateway on
loopback.

## Authenticated backend regression suite

Run `tests/build_native.sh` and `tests/check_auth.sh` from the repository
root. The mock-linked owner and the native gateway exchange encrypted
synthetic data in the detached occurrence regression. No live account
or production service is required.


## Offline phone regression tests

The Linux integration job runs `TestFamilyPhoneSync` with the mock owner,
an activated gateway and an HTTPS reverse proxy. It verifies individual
DAV properties, downloads 2,978 synthetic phone-only contacts and two
calendars (1 and 11 events), restarts DAV and checks for unexpected deltas.
The gateway tests separately block inventory during discovery.

To also run Apple's URLSession, XML and Contacts parsers, use a Mac with
Xcode and an installed iOS Simulator runtime. From the repository root run

```sh
PROTONSYNC_AUTH_MOCK_BIN="$PWD/proton/build/protonsync-auth-mock" \
PROTONSYNC_DAV_BLOOD_BIN="$PWD/dav-blood/davpilot" tests/ios/check.sh
```

Pass a simulator device type ID and runtime ID as arguments to override
iPhone 17 and iOS 27.2. This creates and removes its own simulator. It uses
only synthetic data and a pinned loopback certificate. It does not exercise
Settings enrollment, the system sync daemon, production routing or Proton.


### Family phone calendar coverage

Use `PROTONSYNC_DAV_FAMILY=1` in the affected family's DAV service
environment with a matching upgraded owner. This also works for a single
family directory served over loopback. Install the owner binary first.
Standalone site mode remains bounded. Keep `config.json`, including its
original absolute dates, calendar pins and grants, unchanged. The family
service reads the approved calendars across all dates. No credentials,
aliases, permissions, existing sync tokens or contact journals need to
change.

The owner follows Proton's [calendar export sequence](https://github.com/ProtonMail/WebClients/blob/main/packages/calendar/export/export.ts)
with a [total count](https://github.com/ProtonMail/WebClients/blob/main/packages/calendar-settings/exportModal/ExportingModalContent.tsx),
ID pages of 100 and paced event reads. It yields the socket every four
records. Duplicate IDs, incomplete pages, unmatched exceptions, unsupported
event data or changed membership prevent publication. A series and its
exceptions are one DAV resource. Above 16 records, an available
[model cursor](https://github.com/ProtonMail/WebClients/blob/main/packages/calendar/calendarModelEventManager/index.ts)
allows bounded reuse of encrypted records. Retry-After backoff is
shared with contact traffic. The existing 60-second validated DAV cache
still applies. Larger inventories can span several request deadlines.
Partial batches never generate deletions.

Check each calendar in `health.json` for `all_dates: true`, a fresh
completed scan, expected record count and no new failures. A failed
inventory returns 503 and preserves the last journal. `calendar_limit`
means the calendar exceeds 512 provider records including exceptions.
`calendar_size` marks the 8 MiB provider payload cap. The aggregate DAV
body cap is 2 MiB. `calendar_ids` indicates a failed or inconsistent count
or ID listing. `calendar_recheck` can indicate an unreadable event, an
unmatched detached occurrence or membership changes. `calendar_parse`
means a DAV event failed validation.

Back up `calendar-full-*.json` together with `sync-*.json`. These markers
prevent a missing family environment setting from silently shrinking
the index. On `calendar_scope`, restore that setting. Never run an older
gateway against expanded journals. Keep the phone disconnected during
rollback and restore matching binaries, configuration and pre-upgrade
journals together after accounting for intervening writes.

# Invite a member to ProtonSync

Ask your agent to “invite alex@example.invalid to my ProtonSync server”.
After approval, the issuer registers that address with the server and
sends an invitation with a private sign-in link. The member opens it, signs
in and chooses permissions. No reply, SSH, Linux login, GnuPG setup or
terminal approval is required from the member. The inviting agent does
not receive the sign-in link or the credentials in its tool result.

This is an opt-in, trusted family deployment. The VPS administrator and HTTPS
proxy must be trusted. Each account has its own owner, worker, adapter socket,
policy and one active 90-day bearer. The link cannot be reused to replace an existing enrollment.
This supports [MCP Streamable HTTP](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports)
POST with a bearer and a known Content-Length. The member's bot uses
the supplied stdio client with a private home and Node 20+. OAuth-only clients,
SSE subscriptions, chunked requests and SimpleLogin are unsupported.
Existing local stdio and phone credentials stay separate. An agent does
not inherit shared calendars, phone grants or access to another mailbox.

## Private startup YAML

After verifying the package, work in its extracted directory. Keep the
deployment file outside the package and the source checkout. The repository
contains only remote.example.yaml with reserved example names. Replace all
three hosts and the sender before use. The issuer public key can stay
"pending" while preparing the issuer. No Proton or agent secrets belong here.

```sh
install -m600 remote.example.yaml "$HOME/remote.yaml"
# Edit the private copy, then preview the matching service settings.
./remote.sh render issuer "$HOME/remote.yaml"
./remote.sh render browser "$HOME/remote.yaml"
./remote.sh render caddy "$HOME/remote.yaml"
```

Use the flat YAML mapping shown in the example. All fields except the optional
profile signing paths are required.
Use lowercase DNS names without scheme, path or port. Use plain scalar
values or simple double quotes. Blank lines and comments are accepted.
Nested mappings, duplicate or unknown fields, escapes, tags, document
streams and environment expansion are rejected. The installer uses jq
to validate this restricted format. All names below are examples.

Optional `profile_sign_cert` and `profile_sign_key` are absolute paths to a
PEM certificate chain and matching private key. The same values may be
supplied as `PROTONSYNC_PROFILE_SIGN_CERT` and `PROTONSYNC_PROFILE_SIGN_KEY`.
At startup the installer copies those files into a root-owned runtime
bundle. Enrollment processes can read the copy; they never receive Caddy's
private certificate store. Leave both unset to keep serving unsigned
profiles. After TLS renewal, `remote.sh reconcile` validates the signing
pair and replaces the runtime bundle. When the configured paths are copies
under /etc/protonsync-remote/, reconcile also looks for a newer matching
certificate in the reverse proxy store and refreshes those copies. A custom
administrator certificate that does not match the proxy identity is left
unchanged. `remote.sh status` reports signing state and certificate expiry.
A warning is logged when the certificate is near expiry or signing falls
back to an unsigned profile.

## Prepare the issuer once

1. Use the same verified native suite build for the issuer and droplet.
   Follow [upgrade](UPGRADE.md) for an installed native connector. If it
   is a legacy system, follow [migration](README.md) or [tini](CONTAINER.md)
   with the owner. Preserve existing approvals, sessions and DAV state.
2. The **issuer's human login owner** follows [invitation configuration](../proton/transport/FAMILY.md).
   Verify the Proton account, active sender, send grant and INBOX. Preserve the
   default sender. In the private owner directory set the mode-0600
   `dav-invitations.json` to the issuer output after reviewing existing settings.
   This switches this issuer's **new** invitations to agent enrollment.
   Finish pending phone invitations before switching. Existing phone
   pairings and the separate DAV receipt endpoint are unaffected.

   ```json
   {"origin":"https://auth.example.invalid","sender":"bot@example.invalid","agents":true}
   ```

3. Grok uses the authorized local stdio connector and calls
   `dav_invitation_info` with `{"sender":"bot@example.invalid"}`. Require
   `enabled=true`, `agents=true`, the exact origin and sender, and the expected
   subject and text. Stop if any check fails. Pin the returned **public_key**
   in issuer_public_key using a trusted channel. Never export the issuer's private
   files or signing database. This check sends no email.

## Upgrade a managed droplet

Pause invitations until both hosts have the same build. For the original
managed remote release (`4a73a12`) or a web portal installation, back up the
Caddyfile and remote configuration privately. From the verified new suite
directory run the following commands.

```sh
sha256sum -c SHA256SUMS
sudo /opt/protonsync-remote/remote.sh status
sudo ./remote.sh upgrade
```

Keep the existing YAML, issuer key and phone gateway. The upgrade stores a
root-only snapshot of the previous executables and auth routes in
`/var/backups/protonsync` (mode 0700) and prints that path. It keeps the last
three snapshots by default, or `PROTONSYNC_BACKUP_KEEP` when that value is a
positive integer, and never deletes the snapshot named in
`/var/backups/protonsync/remote-rollback`. Older leftover directories matching
`/opt/.protonsync-remote-previous.*` are moved into the same backup directory
before retention runs. Restore the designated snapshot with
`sudo /opt/protonsync-remote/remote.sh rollback`. Rollback replaces managed
executables and auth proxy snippets only. Member homes, credentials, pairings,
the receiver ledger and remote YAML stay in place. If an upgrade stops after
writing its snapshot, the next upgrade refuses to start until rollback restores
that original snapshot.

Before writing a snapshot the upgrade refuses to start when the root
filesystem has less than 1 GiB free or is more than 85% used, and prints the
measured usage. After a successful checksum-verified upgrade, verified
`protonsync-*-linux-*.tar.gz` archives and a checksum-verified
`$HOME/protonsync-native` staging tree in the operator home are removed.
`remote.sh status` reports `root_disk used=N% free_bytes=N backups=N`.

Merge the DAV import in the example below before the site's fallback
handler. Validate and reload Caddy, then check that /agents loads /join.js
and existing phones still sync. Upgrade the issuer following [UPGRADE.md](UPGRADE.md).
Old reply-based invitations need a new invitation after the upgrade. Preserve
existing enrolled users. Only an unused locked slot can be converted to
browser enrollment automatically.

## Droplet installation

The supplied script targets a fresh remote installation alongside the existing
phone service. Use Ubuntu 24.04 with systemd, Caddy running as caddy, jq, GnuPG,
loginctl, util-linux, CA certificates and tzdata. Point auth.example.invalid and
mcp.example.invalid at the droplet and verify both IPv4 and any IPv6 records.
Expose HTTPS and keep receiver_port local. Preserve dav.example.invalid and all existing
phone routes. Back up Caddy configuration and check for conflicts in the
psr- and pso- unit and account names before installation.

Restrict Caddy administration to the service
user. Use a [private Unix admin socket](https://caddyserver.com/docs/caddyfile/options#admin)
in the global Caddy block, e.g. `admin unix//run/caddy-admin/admin.sock`.
For the standard /usr/bin/caddy service, merge this systemd drop-in, adjusting
the binary path if necessary.

```ini
[Service]
RuntimeDirectory=caddy-admin
RuntimeDirectoryMode=0700
ExecReload=
ExecReload=/usr/bin/caddy reload --config /etc/caddy/Caddyfile --address unix//run/caddy-admin/admin.sock
```

From a verified, root-controlled extracted **protonsync-native** directory,
check the completed YAML. This installer refuses
an existing remote installation. Never clear its directories to retry.

```sh
sha256sum -c SHA256SUMS
./remote.sh check "$HOME/remote.yaml"
sudo ./remote.sh install "$HOME/remote.yaml"
sudo /opt/protonsync-remote/remote.sh status
```

Merge the rendered caddy settings into /etc/caddy/Caddyfile. Keep existing phone handlers
in the same auth site, using a final handle for any catch-all. Leave access
logs, header tracing, request dumps and retries disabled. The generated
[reverse proxies](https://caddyserver.com/docs/caddyfile/directives/reverse_proxy)
use one HTTP/1.1 request per Unix connection. Never forward pairing cookies to
unrelated applications. Both the phone page and agent page share a trusted host.

```caddyfile
auth.example.invalid {
    import /etc/protonsync-remote/auth/*.caddy
    # Retain existing phone handlers and any original /family/join here.
}
dav.example.invalid {
    @davReads method PROPFIND REPORT
    encode @davReads zstd gzip {
        match {
            header Content-Type application/xml*
        }
    }
    import /etc/protonsync-remote/dav/*.caddy
    # Keep the existing DAV upstream in a final fallback handle.
}
mcp.example.invalid {
    import /etc/protonsync-remote/mcp/*.caddy
    handle {
        respond 404
    }
}
```

Validate before changing the running configuration. Switching admin listeners
requires a one-time Caddy restart during a maintenance window.

```sh
sudo caddy validate --config /etc/caddy/Caddyfile
sudo systemctl daemon-reload
sudo systemctl restart caddy
sudo systemctl reload caddy
curl -fsS https://auth.example.invalid/agents | grep -q 'Join ProtonSync'
curl -sS -o /dev/null -w '%{http_code}\n' https://mcp.example.invalid/mcp/unknown
sudo systemctl start psr-sync.service
```

Expect 404 on the unknown endpoint. Verify existing phone setup and DAV
discovery still respond as before. After upgrading the native DAV gateway,
the phone setup owner can merge the browser output into its existing private
`browser.json` to show the agent link at /. Preserve both original origins.
The direct invitation link works without this optional homepage change.

## Grok's workflow

1. Resolve a single exact recipient. Confirm the approved sender and the
   template returned by `dav_invitation_info`. The private link marker
   is replaced inside the issuer at send time. Get approval for the
   recipient and message. Call `invite_dav_member` once with
   `{"sender":"bot@example.invalid","address":"alex@example.invalid"}`.
2. The issuer reserves the address, posts a signed v2 registration to
   /family/agents and requires acknowledgment of that exact account
   before submitting mail. Failure or timeout leaves a 24-hour reservation.
   Check uncertain sends before retrying. A `link_sent` result confirms
   submission, not completed enrollment. Do not poll for replies or call
   `verify_dav_reply` in agent mode. Legacy phone invitations keep their
   existing reply-based flow.
3. The receiver records the ticket and signals an immediate reconcile.
   systemd prepares the account with a locked, non-login service identity,
   encryption key, isolated sockets and Caddy routes. The periodic timer
   remains a fallback if that signal is missed. Check the redacted status
   if provisioning stalls. An inactive owner is normal until approval. Status also reports
   each member DAV and join socket or service, and marks enrollment as
   `pending`, `ready` or `invalid`. A phone that connects before enrollment
   receives `401` until the member finishes setup. Upgrade and the periodic
   reconcile reset failed member DAV sockets after that window and leave
   intentionally stopped sockets inactive. Never open the invitation link
   or request an authentication value from the member.

## In the member's browser

The sign-in page is a ProtonSync client hosted by the family administrator.
Only proceed on the expected HTTPS hostname and if you trust the server
operator. The operator controls both the delivered browser code and the
server. Use a modern JavaScript-enabled browser. Disable link rewriting
and third-party page scripts on this origin. Do not add analytics or
service workers. The fragment in the private link is removed from the
address bar. It is sent only inside same-origin POST requests.

1. Open the invitation within 24 hours. The invited address is filled in
   from the private link. Confirm it and continue. It must be an active
   Proton address usable for sign-in. Refreshing or reopening the same
   link resumes unfinished setup. Proton verification opens in a new tab
   because that page cannot be embedded. After the link is opened, setup
   checks automatically when you return, with a short cooldown between
   attempts. Use the link again if the server is still provisioning.
   Browser setup has a 15-minute window and is
   limited to four starts per service lifetime.
2. Sign in with ProtonSync. The bundled Proton SRP library verifies the
   signed parameters and computes proofs locally. Neither account nor
   separate mailbox passwords are sent to the server. The owner service
   submits an authenticator code to Proton when required. It checks the
   invited address and validates the derived mailbox key. Supported flows
   include SRP versions 3 and 4, optional authenticator codes, separate
   mailbox passwords and supported Proton verification challenges.
   Security-key-only accounts are unsupported.
3. Review access and approve. Mail, Drive, Calendar and Contacts each start
   selected and enable the standard operations. Calendars
   start selected (choose up to 32 manually for larger inventories). On iPhone, iPhone sync starts selected.
   Consent always starts unchecked. Selecting a phone enables calendar sync by
   default when calendars exist. You can turn it off for contacts only.
   Only after approval is the session, including its
   derived mailbox secret, encrypted with the service identity's GnuPG
   key. That key unlocks unattended on this VPS. Encryption alone does
   not protect against a compromised server. The host is trusted with
   the full account session. The agent and devices each have separate
   permissions and credentials.
4. If you selected Grok, choose **Copy Grok message** on the final page
   or copy the two lines from **Your ProtonSync setup** in Proton Mail.
   Paste them only into your own private bot chat. The link works once
   for 72 hours. Anyone with the link can claim the access you approved.
   No second browser confirmation is needed. Never share the original
   invitation or the phone password. The bot needs permission to install
   a local stdio MCP connector. Its access expires 90 days after pairing.
5. Save each phone password before closing the page. For [iPhone](#iphone-discovery),
   use the attachment or **Install on iPhone**. On Android scan the local
   DAVx⁵ QR code, or copy the displayed URL, member email username and
   Android password. The QR code is generated in the browser, hidden after
   15 minutes, and cleared when setup is closed or cancelled. Saved copies
   of the QR or password remain sensitive. Existing phones that still use a
   `family-<hash>` username keep working.

To add another phone after enrollment, the administrator runs
`sudo /opt/protonsync-remote/remote.sh pair-device LABEL DEVICE --android`
or `--iphone` on a private terminal. Confirm the member label and device
name first. The command adds one new per-device credential, keeps existing
phones, scopes, calendar identities and sync journals, and prints a
one-time QR code or the iPhone copy fields. It does not reset enrollment.
Never paste the password or QR contents into chat or logs.

   When the verified Proton address supports sending, ProtonSync attempts
   one encrypted email from that address to itself after approval. The
   message contains only the selected setup items. The server sends it
   independently of the inviting agent and the member’s Grok send grant.
   The final page has the same setup items even if email delivery fails.
   Keep the page open until you have saved them. The sign-in link cannot
   reveal them again.
   This release covers initial setup. If an existing account needs
   recovery or renewal, the operator issues a private reissue link.
   Never reset a running account merely to issue another invitation.
   An old invitation cannot reveal or replace credentials. For emergency
   disablement stop its psr-, psjoin- and psdav- sockets and services
   and the pso- path and service. Revoke the Proton session in the
   account's security settings when disconnecting the server.

## iPhone discovery

1. Sign in, choose **iPhone** and approve. On an iPhone the box starts checked.
2. Save the iPhone password on the setup screen.
3. Open **ProtonSync.mobileconfig** from Proton Mail on the iPhone. In Settings,
   choose **Profile Downloaded → Install** within eight minutes of downloading.
   Check the profile lists the configured DAV host. When a signing certificate
   is configured, iOS shows the profile as verified. Use the saved
   password for each account when prompted.

The attachment configures CardDAV and optionally CalDAV. It contains no
password, bearer or invitation link. The attachment does not expire.
The same file is available on the final page via **Install on iPhone**
for 15 minutes using a secure HttpOnly cookie.
A used invitation cannot show the password again. To recover a lost
phone password or install a newly signed profile, ask the operator for a
private reissue link. Open that link, sign in with Proton, and confirm
that the selected phone password will be replaced. The previous password
for that phone stops working. Other devices, pairing, permissions and
sync history stay unchanged. Save the new password before closing the
page. For iPhone, install the newly signed profile and enter the new
password when asked.

The administrator creates one short-lived reissue capability with:

```bash
sudo /opt/protonsync-remote/remote.sh reissue alex@example.invalid iphone
```

Use `android` instead of `iphone` to replace the Android password. The
command prints a one-use URL that expires in 15 minutes. Deliver it
privately. Only a hash of the capability is stored. The member must sign
in and confirm before the device credential is rotated. Issuing a new
link replaces any unused previous reissue for that account.

For manual setup, add
CardDAV and, if enabled, CalDAV separately. Use the DAV hostname, the
member email address as the username and the password for that iPhone. Leave SSL
enabled on port 443. The account URL is `https://dav.example.invalid:443/protonsync/`
with the configured DAV host. The unauthenticated discovery response is
401. Authenticated PROPFIND on the discovery URL redirects to /protonsync/
with 307. The principal and calendar home should return 207.

When upgrading the gateway, drain sessions and restart active web-enrolled
owner and DAV services to load the new executables. On startup the owner
can supply missing legacy display names and colours from its own Proton
memberships. The DAV service applies these only to authorized calendars
with placeholder names and matching identity pins. Pairings, grants and
sync bindings stay intact.

## Member bot


An existing verified connector for this account can keep working without
a new enrollment. An approved email address alone does not identify a bot.
For a new connection use the signed-in member's private, unprivileged bot
account with its own home. The public /connect.txt instructions use the
configured hosts and include the SHA-256 of the packaged client. Verify
the client against the trusted suite before use. Register it as a local
stdio MCP command using absolute paths, preserving other servers. It uses
only Node built-ins. No Node runtime is needed on the gateway.

```sh
# Supply only the complete one-use /connect.txt# URL over private stdin
node protonsync-grok.mjs pair auth.example.invalid mcp.example.invalid
# After the client confirms pairing
node protonsync-grok.mjs check
# Command for the host's MCP registry
node /absolute/path/to/protonsync-grok.mjs stdio
```

The helper stores a locally generated random credential in a user-only
~/.protonsync-grok/connection.json and submits its account and host-bound
digest for pairing. Approval stores the pending worker policy and a digest
of the random link, scoped to the member and configured hosts. The original
invitation and this 72-hour link have independent deadlines. Opening the
public guide does not pair a bot. Only the first valid pairing POST can
activate the approved policy. The helper refuses to replace a different
account. Older open sessions may still require browser confirmation.
Never request the connection file or expose it to a shared bot.

## Upgrade one existing family member's MCP permissions

This is an owner operation for older web enrollments that already selected
Mail, Contacts, Calendar and Drive and have approved sending addresses.
No MCP tool or web request can authorize this change. Obtain the account
owner's approval for the exact address, bot and permission additions.
The upgrade is offline and leaves native MCP, phone access, sync state,
calendar selection, Drive root, senders and existing restrictions intact.

Use the verified protonsync-auth executable from the same release for
the commands, the member's owner service and its web join service. Use
the actual member address, verified family label and installed binary path.
A preview can run while the member is online. It displays only the pairing
state, the additions and a review digest. It never prints a credential.

```bash
address=alex@example.invalid
label="family-$(printf %s "$address" | sha256sum | cut -c1-16)"
owner=pso-$label
auth=/opt/protonsync-remote/protonsync-auth
family_access() {
    sudo -u "$owner" -- env -i PATH=/usr/bin:/bin HOME="/home/$owner" \
        PROTONSYNC_AUTH_DIR="/home/$owner/.local/share/protonsync-auth" \
        "$auth" --family-access "$1" "$address" "${@:2}"
}
family_access preview
```

A review adds missing system folders, mail content, drafts, sending,
organization, folder operations, attachments and clearing Trash and Spam.
It enables Drive browsing, download, upload, file edits and tree writes,
contact details, creation, editing and groups, and calendar creation,
editing and deletion of events and RSVP. This is the four-service web
enrollment preset. It does not add mail rules or scheduling, calendar
administration, Drive sharing or ACL permissions. Granting access never
authorizes sending mail or clearing folders on the owner's behalf.

- For `paired`, verify the intended bot can already connect to this family
  endpoint. Use `apply` with the exact review digest. The pairing and its
  expiration stay fixed.
- For `unclaimed`, prefer having the intended bot redeem the original link
  first. Check the connection and preview again. A change in pairing invalidates
  the earlier review. Only if the owner explicitly approves extending the
  **unused link itself**, substitute `apply-unclaimed` for `apply`. Anyone
  holding that link can claim the broader access once before the original
  deadline. The command never issues a link or pairs a bot by itself.
- For `unchanged`, no migration is needed. If the link or pairing has
  expired, the files disagree or a service is absent, stop and investigate.
  Never edit the permission files by hand or reset the member.

Drain the member's requests. Quiesce its psr, psjoin and psdav sockets
and services, any accepted workers and the pso path and service. Verify
the access directory is owned by the member with the matching psr group
and mode 2750. Take a private consistent backup of the member's policy,
worker snapshots, pairing state and unit overrides preserving file metadata.
Keep these services stopped until commit or rollback. Recheck the review
against the approved additions. Use the same review value for each step.

```bash
family_access apply "$review"
family_access commit "$review"
family_access preview
```

Expect `staged`, `finished` and a review with state `unchanged`. On interruption
run preview again. If it returns `staged`, recover the review value from that
output and run `family_access rollback "$review"` before retrying. Rollback
accepts only the original and proposed file versions. If it fails, preserve
the journal and investigate offline. A committed upgrade requires the
consistent pre-change backup for rollback. Never restore a consumed link
or a revoked pairing.

Restore the original activation state, starting the owner before DAV.
Check the actual family MCP endpoint with tools/list and capabilities
with `{"check_services":true}`. Confirm all four services and the expected
operations. Verify DAV counts and sync tokens separately. A native MCP
check cannot verify the remote worker.

## Operations


The installer saves /etc/protonsync-remote/remote.yaml as root with mode 0600.
At boot psr-config.service validates it and prepares worker hosts and receiver
settings before activation. Missing or invalid settings prevent startup.
`psr-sync.path` watches the receiver ticket trigger and starts
`psr-sync.service` as soon as a family invite is issued or re-issued.
`psr-sync.timer` still reconciles on the configured interval.
For changes, back up the YAML, drain requests and validate the edited file
with `sudo /opt/protonsync-remote/remote.sh check /etc/protonsync-remote/remote.yaml`.
Use `sudo /opt/protonsync-remote/remote.sh apply` in a maintenance window to
refresh generated units, socket concurrency, timer and proxy settings.
To recover one enrolled phone, run
`sudo /opt/protonsync-remote/remote.sh reissue ADDRESS iphone` or
`android` and deliver the printed URL privately.
A single apply also creates the signing group when profile signing is first
configured and adds existing join users before those workers are restarted.
Review any changes to the separate issuer, browser and Caddy site blocks
before applying. Do not change the auth origin on an enrolled installation.
Signed receipts and the receiver ledger are bound to it. A change of MCP
hostname invalidates previous bearer approvals and requires new pairing.

After upgrading, run `sudo /opt/protonsync-remote/remote.sh apply` so Caddy
routes both the member email username and any existing `family-<hash>` phone
login to that member. New enrollments show the email address as the phone
username. Already enrolled phones keep their original `family-<hash>` login.

Up to 16 labels can be provisioned. By default each has two simultaneous HTTP workers
at most. The shared slice defaults to one CPU, a 640 MiB soft memory limit
and an 896 MiB hard limit. These are ceilings, not capacity guarantees.
Check memory pressure before adding accounts. Adjust cpu_percent, memory_high_mib and
memory_max_mib only if the host has headroom. A busy or terminated
request may have taken effect. Inspect state before repeating any write.

If a reload fails, correct the configuration and run
`sudo /opt/protonsync-remote/remote.sh reconcile`. The reload marker stays
until success. For rollback stop the timer, remove the three imports and
validate and reload Caddy. Stop remote MCP, browser and DAV sockets, owner paths and services,
and psr-family.service. Keep the registry, private account directories and
existing phone services intact. No remote data is removed automatically.

### Optional administrative capabilities

On the new sign-in page, the four service switches remain selected by
default. **Additional permissions** starts unchecked. The member can enable
mail rules and scheduling with a send-capable mailbox, or calendar settings
and sharing with calendar access. This does not issue new permissions to
previously paired workers.

For an existing paired member with all four services, use the procedure
above with `preview-admin` in place of `preview` and `apply-admin` in place
of `apply`. The regular `commit` and `rollback` commands are unchanged.
This adds the standard upgrades plus filters, scheduling and calendar
administration. The approved sender, phone grants, existing account,
selected calendars, expiry and bot binding are preserved. An unused or
expired pairing cannot use this mode. Do not change a pending link.

To include Drive publishing and ACLs, first confirm the exact private
folder, destination alias and separate sharing folder with the owner.
Both folders should already exist. On a previously whole-Drive scope,
this mode **narrows normal Drive operations to the private folder**.
Folder paths are relative to Drive. The share destination must be outside
the private tree. Use the same three arguments for preview and apply.
For example, the following commands are for a member who explicitly
approved these example paths and all additional capabilities.

```bash
family_access preview-admin Private Team Published/Team
# Review all additions. After approval and after quiescing the slot
family_access apply-admin "$review" Private Team Published/Team
# Verify the staged state before committing
family_access preview
family_access commit "$review"
```

A changed path or alias invalidates the review. Inspect the audience of
the destination before any publication. The change itself does not create
folders, share files, add recipients or send mail. Do not enable it
automatically for members who need whole-Drive operations. An isolated root
also prevents provider Trash access, even though the service may advertise
those tools in discovery.

### Family calendars across dates

New family DAV units set `PROTONSYNC_DAV_FAMILY=1`. For an existing
enrollment upgrade the owner first, then enable this variable on the
corresponding family DAV service only. Keep the original dates, identities,
device grants and journals. Read the [calendar guidance](../dav-blood/README.md)
before enabling it. Require a complete result with `all_dates` and no
unexpected removals. Restoring an older gateway requires restoring its
matching pre-upgrade journals as well.

### Diagnosing phone batch downloads

Fresh installs, upgrades and subsequent apply commands write the same restricted
compression settings to the managed /etc/protonsync-remote/dav/initial.caddy,
using a separate matcher name. An existing DAV site only needs to import
/etc/protonsync-remote/dav/*.caddy. Previously added manual compression blocks
remain compatible.
A client must offer a supported encoding. Check a large PROPFIND or REPORT
with gzip, verify its decompressed response and keep access logs private.

For one enrolled socket-activated member set
`Environment=PROTONSYNC_DAV_METRICS=1` in its DAV service override during
a maintenance window. After a restart, `dav-request` lines in the service
journal show method, collection type, status, elapsed milliseconds, bytes
and a coarse unverified client family. Metrics cover parsed /protonsync/
requests up to response construction including headers, before compression
or socket delivery. They cannot count requests rejected by the proxy or
confirm phone writes. No path, identity, headers, body or raw user agent
is included. Unset this optional flag after diagnostics. Never enable raw
request logging to measure sync.

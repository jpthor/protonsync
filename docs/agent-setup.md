# Agent setup and user guide

This guide is for an AI agent that a user asked to set up ProtonSync, and
for that agent’s explanation to the user. Follow it in order. Keep every
secret off chat, logs, git and issue trackers.

If ProtonSync is already installed and the agent only needs mailbox
access, follow [AGENTS.md](../AGENTS.md) and [CONNECTOR.md](../CONNECTOR.md).

## Ask the user which mode they want

Ask this before installing anything:

> Do you want ProtonSync **locally on this computer**, or on an
> **always-on VPS with a domain**?

Explain the trade-off in plain language:

**Local (this computer).** ProtonSync runs on the agent’s computer or the
user’s machine. The agent can use Proton Mail, Drive, Calendar and
Contacts through MCP. There is no server, domain or public HTTPS
endpoint, and the cost is lowest. It only works while that machine is
online. Phones cannot sync Contacts or Calendar from the internet, and
family members cannot enroll remotely.

**VPS (domain + HTTPS).** ProtonSync runs on a small Linux server that
stays on. Phones can sync Contacts and Calendar from anywhere: iPhone
installs a `.mobileconfig` profile, Android uses DAVx⁵. The agent can
reach MCP remotely. A family can have isolated accounts on the same
server. This needs a Linux VPS with about 512 MB–1 GB RAM, DNS records
and TLS, usually with Caddy.

Recommend local when the user wants an agent on this machine to work with
Proton and does not need phone sync or other people. Recommend a VPS when
phones should stay in sync, the laptop may be closed, or more than one
person needs access.

Wait for the user’s choice. Do not start a VPS deployment because a
domain was mentioned in passing, and do not promise phone sync on a local
install.

## What to ask the user for

Ask only for what the chosen mode needs. Never ask the user to paste a
Proton password, 2FA code, recovery phrase, device password, invitation
link or MCP bearer into chat.

### Both modes

- Which Proton account address to enroll (`user@example.com`)
- Which Linux login will be the human owner, and which unprivileged
  Linux login the agent will use
- Which services to enable first: Mail, Drive, Calendar, Contacts
- Whether sending mail, editing contacts or editing events should be
  allowed, or read-only to start
- Confirmation that the user will complete Proton sign-in, 2FA and any
  CAPTCHA themselves

### Local only

- Confirmation that this computer can stay available when the agent
  needs Proton
- Confirmation that phone sync and remote family access are out of scope

### VPS only

- SSH or console access for the administrator, or confirmation that the
  user will run the privileged install commands
- A domain the user controls
- DNS names to use, for example `dav.example.com`, and for family mode
  also `auth.example.com` and `mcp.example.com`
- VPS size: Ubuntu 24.04, systemd, about 512 MB–1 GB RAM
- Whether this is a single-user phone server or a multi-user/family server
- For family mode, the exact Proton address of each person to invite,
  one at a time, and approval of each invitation message

## Decision tree

1. If the user wants only agent MCP access on a machine that can stay
   available, use **local**.
2. If the user wants iPhone or Android Contacts/Calendar sync, always-on
   access, remote MCP, or family members, use **VPS**.
3. If the user wants both, install the VPS deployment. A local agent can
   still use MCP against that server after pairing.
4. If the host is an existing ProtonSync install, do not reinstall.
   Follow [upgrade](../native/UPGRADE.md) or
   [family upgrade](../native/REMOTE.md#upgrade-a-managed-droplet).

## Operational guardrails

- Never log, print, screenshot or commit credentials, tokens, session
  files, device passwords, QR payloads, invitation links or MCP bearers.
- Keep secrets out of git, issues, pull requests and chat.
- Leave Proton sign-in, 2FA, CAPTCHA, permission approval, phone profile
  install and QR scanning to the user.
- Verify GitHub Release checksums before extracting or installing.
- Back up private state before upgrades.
- After deploy or upgrade, verify MCP capabilities and collection health.
- Stop on the first failed check. Report the status. Do not retry a
  declined login or invent a fallback web session.
- Use only `/usr/local/bin/protonsync-mcp` over MCP stdio for mailbox
  access on a local connector. Pass no arguments or credentials.

## Install from a verified GitHub Release

Current full-suite GitHub Releases publish Linux x86-64 archives. On
ARM64, build from a trusted checkout with `./install.sh --build` unless
the chosen release includes a matching suite archive.

1. Open [GitHub Releases](https://github.com/jpthor/protonsync/releases)
   and choose the release the user approved.
2. Download `protonsync-suite-linux-x86_64.tar.gz` and `SHA256SUMS` from
   that same release.
3. Verify before extracting:

   ```sh
   sha256sum -c SHA256SUMS
   ```

   Stop if the checksum fails.
4. Extract the archive and, inside the extracted tree, run
   `sha256sum -c SHA256SUMS` again.
5. Read the packaged `README.md` and [native/README.md](../native/README.md).

A source build is also valid when the user asked to build from this
repository. Build as a regular user. Install as root only after the
archive checksum matches.

## Local setup

Use this path only after the user chose local mode.

1. Confirm the host is Ubuntu or Debian with systemd, GnuPG, tzdata, CA
   certificates and Bash.
2. Create or confirm two distinct unprivileged Linux users: the bot and
   the login owner. The bot must not have access to the owner profile,
   GPG keys, worker configuration or owner socket token.
3. Install the verified suite:

   ```sh
   sudo ./install BOT_LINUX_USER --owner OWNER_LINUX_USER
   ```

4. Tell the user to complete [private enrollment](../proton/ENROLLMENT.md)
   on their own terminal as the login owner. Wait until they report that
   enrollment finished. Do not ask for the password or CAPTCHA link.
5. After the administrator provisions the approved worker scope and
   starts the owner and socket, connect MCP:

   ```json
   {
     "mcpServers": {
       "protonsync": {
         "command": "/usr/local/bin/protonsync-mcp",
         "args": []
       }
     }
   }
   ```

6. Run the [connector check](../CONNECTOR.md#check-and-connect-the-bot):
   `tools/list`, then `capabilities` with `{"check_services":true}`.
7. Explain that this local install does not publish a phone sync
   endpoint. If the user later wants iPhone or Android sync, switch to
   the VPS path.

## VPS setup

Use this path only after the user chose VPS mode and provided the domain
and administrator access.

1. Confirm Ubuntu 24.04, systemd, Caddy, jq, GnuPG, CA certificates and
   tzdata. Confirm DNS for each required hostname points at the VPS.
2. Install the verified native suite as in the local path, or follow
   [family droplet installation](../native/REMOTE.md#droplet-installation)
   when the user wants multi-user enrollment.
3. Configure HTTPS. DAV stays on loopback. Caddy terminates TLS and
   proxies only the intended hosts. Disable access logs, header tracing
   and request dumps. For family mode, render and merge the Caddy
   snippets from a private `remote.yaml` as described in
   [native/REMOTE.md](../native/REMOTE.md).
4. Have the human owner enroll privately, or have each invited member
   complete browser enrollment on the expected HTTPS auth host.
5. Pair phones only after enrollment is ready. See the pairing section
   below.
6. Connect MCP. Local bots on the VPS still use
   `/usr/local/bin/protonsync-mcp`. Family members use the private
   pairing message from their own setup page.
7. Verify health before telling the user that setup is complete.

Single-user VPS phone sync follows [DAV enrollment](../proton/ENROLLMENT.md#prepare-a-dav-device)
and [owner commands](../dav-blood/README.md#owner-commands). Family
enrollment follows [native/REMOTE.md](../native/REMOTE.md). Invite a
member only after the user confirms the exact recipient and message, and
only with `invite_dav_member` as described in [AGENTS.md](../AGENTS.md).

## Pair iPhone and Android

Do this only on a VPS deployment with a trusted HTTPS DAV host.

Tell the user:

- **iPhone.** Open `ProtonSync.mobileconfig` on the iPhone, install the
  profile in Settings, and enter the saved device password when asked.
  Confirm the profile lists the expected DAV host. A signed profile shows
  as verified.
- **Android.** Install DAVx⁵, scan the one-time QR code, or enter the
  displayed HTTPS URL, username and password. Select the ProtonSync
  address book and calendars.

The agent may prepare pairing commands for the administrator, but must
not capture the terminal that prints a password or QR code, and must not
ask the user to paste those values into chat. If a QR expires, revoke
that device label and issue a new pairing.

## Verify health

After services start:

1. MCP `capabilities` with `{"check_services":true}` reports the expected
   backend and approved scope.
2. DAV `--status` shows the gateway running and the expected device
   count. `--health` or private `health.json` shows completed collection
   scans, expected counts and no new failures. Family calendars should
   report `all_dates: true` when that mode is enabled.
3. Family servers: `sudo /opt/protonsync-remote/remote.sh status` shows
   each member `enrollment=ready` after that person finishes setup.
4. Unauthenticated DAV discovery returns 401. Authenticated phone sync
   can wait until the first collection scan finishes.

If a check fails, report the redacted status and stop. Do not delete
journals or reset enrollment to force a green result.

## Backups and upgrades

1. Back up private owner state, DAV configuration, journals and, on a
   family server, `remote.yaml` and member homes. Keep backups off git.
2. Download the new release and verify `SHA256SUMS`.
3. Follow [native/UPGRADE.md](../native/UPGRADE.md) or
   `sudo ./remote.sh upgrade` for a managed family server.
4. Start the owner before DAV. Re-check MCP capabilities and collection
   health.
5. Commit the upgrade only after those checks pass. If they fail, roll
   back with the matching upgrade guide.

## How to explain ProtonSync to the user

Use plain language. Cover these points before asking the user to sign in
or install anything.

**What it does.** ProtonSync lets your AI agent work with Proton Mail,
Drive, Calendar and Contacts. On a VPS it can also keep your phone’s
Contacts and Calendar in sync with Proton.

**Local or VPS.** Local is for agent access on this computer, with no
domain and no phone sync from the internet. A VPS stays on, uses your
domain and HTTPS, and is what phones and family members need.

**Where credentials live.** You sign in to Proton yourself. ProtonSync
stores an encrypted session on the computer or server you control. The
agent does not receive your Proton password.

**Isolation.** On a family server, each person has a separate account
slot, permissions and phone credentials. Your agent does not automatically
see someone else’s mailbox.

**Permissions.** You choose what the agent may do. Reading is separate
from sending mail, editing contacts, editing events or sharing files.
The agent should ask before any write.

**What stays on your hardware.** The Proton session, device passwords and
sync state stay on your machine or VPS. Proton still holds the mailbox
itself.

**What you must do yourself.**

- Choose local or VPS
- Provide domain, DNS and VPS access if you chose VPS
- Sign in to Proton, complete 2FA and any CAPTCHA
- Approve the permissions on the enrollment screen or owner terminal
- Install the iPhone profile or scan the Android QR code
- Keep device passwords private

**What the agent can do.** Download and verify the release, prepare
configuration with example names replaced, run install commands you
approved, connect MCP, check health, and invite a family member only
after you confirm the exact address and message.

## After setup

Give the user a short status:

- Mode chosen: local or VPS
- Host and, for VPS, the public hostnames
- Services enabled
- Whether MCP capabilities succeeded
- Whether phone pairing is waiting on the user
- Where backups were stored
- Any step that still needs the user

Do not include secrets in that summary.

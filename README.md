# ProtonSync

[![Written in Blood 0.0.27](https://img.shields.io/badge/written%20in-Blood%200.0.27-dc1f3a?style=flat-square)](https://blood-lang.org)
[![License: Apache 2.0](https://img.shields.io/badge/license-Apache%202.0-blue?style=flat-square)](LICENSE)

ProtonSync lets an AI agent work with Proton Mail, Drive, Calendar and
Contacts through MCP, and can sync Contacts and Calendar to phones over
CardDAV and CalDAV. It runs on hardware you control. ProtonSync is
independent of Proton AG.

**Want an AI agent to set this up?** Paste this repository URL and say
“set this up for me”. The agent should follow the
[agent setup and user guide](docs/agent-setup.md).

## Choose a deployment mode

Ask which of these two modes you want before installing anything.

### Local (this computer)

Run ProtonSync on the agent’s computer or your own machine. This is the
simplest way to give an AI agent direct MCP access to Proton Mail, Drive,
Calendar and Contacts.

- No server, domain, DNS or public HTTPS endpoint
- Lowest cost
- Works only while that machine is online
- No public HTTPS endpoint for iPhone or Android CardDAV/CalDAV
- No remote access for family members

Choose local when you want an agent on this machine to use Proton, and
you do not need phones or other people to sync from elsewhere.

### VPS (always-on server with a domain)

Deploy ProtonSync to a small Linux VPS with a domain and HTTPS, typically
through Caddy.

- Always-on background sync
- Native iPhone (`.mobileconfig`) and Android (DAVx⁵) Contacts and Calendar
  sync from anywhere
- Remote MCP access
- Isolated multi-user or family slots
- Needs a Linux VPS (about 512 MB–1 GB RAM), DNS records and TLS

Choose a VPS when phones should stay in sync, the agent should work while
your laptop is closed, or more than one person needs their own isolated
account on the same server.

| | Local | VPS |
| --- | --- | --- |
| Agent MCP access to Proton | Yes, while the machine is online | Yes, including remote MCP |
| Public HTTPS for phones | No | Yes |
| Family / multi-user slots | No | Yes |
| Domain, DNS and TLS | Not required | Required |
| Typical host | Agent computer or personal machine | Linux VPS, 512 MB–1 GB RAM |

## What ProtonSync does

- **MCP for agents.** A local or remote MCP client can list, read and,
  when you approve it, change mail, Drive files, calendar events and
  contacts. Optional SimpleLogin alias management uses a separate service.
- **Phone sync.** On a VPS, iPhone can install a signed
  `ProtonSync.mobileconfig` profile. Android can scan a DAVx⁵ QR code or
  enter the displayed server, username and password.
- **Family enrollment.** A VPS administrator can invite another Proton
  address. That person signs in, approves permissions and receives their
  own credentials in the browser.

## Architecture

ProtonSync is a native Linux suite. Application logic is written in
[Blood](https://blood-lang.org). The suite builds and runs without Python.

- **Owner (`protonsync-auth`)** signs in to Proton, keeps a GnuPG-encrypted
  session and enforces the permissions you approved.
- **Worker** exposes MCP tools within that approved scope.
- **DAV gateway** serves CardDAV and CalDAV on loopback. A TLS reverse
  proxy publishes it when phones need to reach it.
- **Installer and remote manager** deploy systemd units, upgrades,
  backups and optional family slots.

The owner links a Go archive for Proton’s SRP and OpenPGP libraries.
Blood manages TLS through statically linked OpenSSL.

## Security and privacy

- Proton passwords, mailbox secrets, device passwords, invitation links
  and MCP bearers stay on the host. Agents must never print, log or
  commit them.
- The login owner completes Proton sign-in, 2FA and any CAPTCHA on a
  private terminal or the enrollment page. Agents do not collect those
  secrets.
- Each family member gets a separate owner, worker, policy and device
  credentials. One member’s agent does not inherit another mailbox.
- Mail, Drive, Calendar and Contacts permissions start from an explicit
  approval. Sending mail, emptying Trash or Spam, and sharing files each
  need a separate confirmation.
- DAV binds to loopback. Publish it only through HTTPS. Keep proxy access
  logs off.
- Live Proton and phone interoperability still needs validation on your
  own accounts. Review [coverage and limits](native/COVERAGE.md) before
  relying on a deployment.

Read [SECURITY.md](SECURITY.md) for credential handling and vulnerability
reporting.

## Quickstart

Use a disposable host and a dedicated test account until you have checked
the workflows you need. Never run installation tests on a machine that
holds real accounts.

### Local Linux host

1. Install GnuPG, tzdata, CA certificates, systemd and Bash on Ubuntu or
   Debian, ARM64 or x86-64.
2. Either build from this checkout as a regular user:

   ```sh
   ./install.sh --build
   ```

   or download a verified [GitHub Release](https://github.com/jpthor/protonsync/releases).
   Current full-suite archives are published for Linux x86-64. On ARM64,
   build from source unless a matching suite archive is attached to the
   release you chose.
3. Verify checksums, then install with two distinct unprivileged Linux
   users: the bot and the login owner.

   ```sh
   sha256sum -c SHA256SUMS
   sudo ./install BOT_LINUX_USER --owner OWNER_LINUX_USER
   ```

   From a source build, use `sudo ./install.sh BOT_LINUX_USER --owner OWNER_LINUX_USER`
   after `./install.sh --build`.
4. The human login owner completes [private enrollment](proton/ENROLLMENT.md).
5. Connect the agent with [MCP stdio](CONNECTOR.md) using
   [`/usr/local/bin/protonsync-mcp`](mcp.example.json).

The installer leaves services disabled until enrollment and activation.
Follow the [Linux installation guide](native/README.md) for migration from
an older connector.

### Linux VPS

1. Provide a domain you control, DNS for the DAV host (and, for family
   mode, the auth and MCP hosts), a Linux VPS and SSH access for the
   administrator.
2. Download the release archive and `SHA256SUMS` from
   [GitHub Releases](https://github.com/jpthor/protonsync/releases).
   Verify the archive against `SHA256SUMS` before extracting.
3. Install the native suite, then configure Caddy (or another HTTPS
   proxy) so DAV, and family auth/MCP if used, are reachable only over
   TLS. Keep the DAV process on loopback.
4. For a family server, copy [`native/remote.example.yaml`](native/remote.example.yaml)
   to a private `remote.yaml`, replace the example hosts, and follow
   [remote enrollment](native/REMOTE.md).
5. Enroll the owner, pair phones, connect MCP, then check health.

Exact agent steps are in [docs/agent-setup.md](docs/agent-setup.md).

## Pair a phone

Phone pairing needs the VPS deployment and a trusted HTTPS DAV origin.

- **iPhone.** After enrollment, install `ProtonSync.mobileconfig` from the
  setup page or the setup email, then enter the saved device password
  when iOS asks. The profile contains no password.
- **Android.** Open DAVx⁵, scan the one-time QR code, or enter the HTTPS
  server, username and password shown on the private setup screen.

Device passwords and QR codes are secrets. Show them only on the owner’s
device. Revoke a lost phone and pair it again.

## Connect an MCP client

Local agents use stdio:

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

Call `capabilities` with `{"check_services":true}` before using optional
services. Family members pair a remote MCP client through the private
setup message from their own enrollment. See [CONNECTOR.md](CONNECTOR.md)
and [native/REMOTE.md](native/REMOTE.md).

## Health and diagnostics

- MCP: `tools/list`, then `capabilities` with `{"check_services":true}`.
- DAV: the gateway owner can run `--status` and `--health`. Private
  `health.json` records scan status, counts and error codes without
  message bodies.
- Family VPS: `sudo /opt/protonsync-remote/remote.sh status`.

Treat health files as sensitive. Do not paste credentials, mailbox
contents or device links into issues.

## Upgrades and backups

Back up private state before an upgrade. Verify the new release
`SHA256SUMS`, follow [upgrade and rollback](native/UPGRADE.md), then
re-check MCP capabilities and DAV health. Family servers use
`remote.sh upgrade` and keep the last snapshots under
`/var/backups/protonsync`. See [encrypted recovery](native/RECOVERY.md).

## Development

Run `native/export-source.sh` in a Git checkout to create a source archive
from HEAD. The [CI workflow](.github/workflows/blood.yml) builds and tests
the archive on Ubuntu 24.04 x86-64. See [CONTRIBUTING.md](CONTRIBUTING.md).

The [legacy reference](https://github.com/jpthor/protonsync/tree/1952659)
preserves the previous Python application. This branch includes a
[native DAV gateway](dav-blood/README.md). Use
[CalDAV series editing](dav-blood/README.md) for detached occurrences
and [Drive access control](proton/transport/DRIVE.md#direct-access-control)
for reviewed membership changes.

## Optional custom domain

Domain ownership lets you move future delivery between providers. It
cannot restore access to stored mail during an outage. The domain
administration steps below are for the owner.

### Before switching

- Enable domain auto-renewal and set an independent renewal reminder.
  Keep a current payment method for both services.
- Protect Proton, DNS and registrar accounts with unique passwords and
  two-factor authentication. Use an independent recovery address that
  works if this domain stops receiving mail. Store recovery codes and
  the Proton recovery phrase offline in a secure location. Never put
  secrets or mail exports here.
- Record existing DNS settings, especially MX and SPF. List every
  address that receives mail and every service that sends for the
  domain. If migrating, keep the previous provider active and accessible.

### Connect the domain

1. Add the domain in a paid Proton Mail account. Publish the verification
   TXT record shown in Proton and verify it.
2. Create your address and any existing aliases before changing MX.
   Leave catch-all disabled unless needed.
3. Publish Proton’s three DKIM CNAME records. Use a single SPF policy
   authorizing Proton and any legitimate senders still in use. Preserve
   existing DMARC enforcement. For a new policy, start with monitoring
   while checking senders, then move to quarantine or reject after
   verifying alignment.
4. Replace the old MX records with the exact priorities and hosts shown
   in Proton. Leave unrelated DNS records intact.
5. Run `bash check-mail.sh example.com` with your domain. Compare the
   results with Proton’s setup screen. The script displays public records
   through the local resolver. A successful exit does not certify delivery.
6. From an independent mailbox, send a unique test to each address.
   Reply from Proton and inspect the received message headers for SPF,
   DKIM and DMARC passes and the correct From address. Check spam
   folders too.
7. If migrating, check both inboxes while DNS caches expire. Copy old
   messages and any late arrivals before closing the old account. If
   inbound delivery fails after switching, restore the saved MX records
   only if the old service still accepts those addresses. Check both
   inboxes again.

### Keep access during failures

- Weekly, export mail directly to encrypted storage using Proton’s
  Export Tool. The files are decrypted. Keep a second encrypted copy
  offline. Weekly exports can leave up to a week of recent mail missing
  from the backup.
- Quarterly, open a sample exported EML and attachment offline, check
  recovery materials and repeat the send and reply test.
- During an outage, check [Proton status](https://status.proton.me/) and
  use your independent address for urgent communication. Avoid changing
  MX for a short interruption. A provider move requires working
  replacement mailboxes and verified DNS.

### Proton instructions

- [Custom domain setup](https://proton.me/support/custom-domain)
- [Recovery of encrypted data](https://proton.me/support/recover-encrypted-messages-files)
- [Mail export and restore](https://proton.me/support/proton-mail-export-tool)

## Licence

ProtonSync uses [Apache-2.0](LICENSE) except where a separate licence applies.

- [ProtonLite and the Proton adapter](proton/LICENSE) use the MIT licence.
- The [web enrollment client and Grok helper](native/portal/LICENSE) use GPL-3.0-only.

See [NOTICE](NOTICE) for attribution and third-party licences. ProtonSync
is independent of Proton AG.

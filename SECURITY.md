# Security

ProtonSync is an unofficial connector for Proton Mail, Drive, Calendar
and Contacts. It is independent of Proton AG.

## Security model

- The **login owner** is a human-controlled Linux account. It holds the
  GnuPG-encrypted Proton session, owner policy and DAV device state.
- The **bot** is a separate unprivileged account. It talks to MCP and
  must not read owner profiles, GPG keys, worker tokens or session files.
- The **worker** exposes only the tools and folders in the approved
  policy. Discovery is not permission to send mail, empty Trash or Spam,
  or share files.
- The **DAV gateway** binds to loopback. Phones reach it only through a
  trusted HTTPS reverse proxy. Device passwords are per phone and can be
  revoked.
- A **family VPS** gives each member a separate owner, worker, policy,
  sockets and credentials. The VPS administrator and HTTPS proxy are
  trusted with the host. Encryption of the session does not protect
  against a compromised server.

Local installs keep MCP on the machine that runs ProtonSync. They do not
publish a public HTTPS endpoint for phones or remote family members.

## Credential handling

- Proton passwords, mailbox secrets, TOTP codes, CAPTCHA links, recovery
  material, SimpleLogin API keys, IPC tokens, device passwords, QR
  payloads, invitation links and MCP bearers are secrets.
- Enter Proton credentials only on the owner’s private terminal or the
  enrollment page. Agents must not request, open or store them.
- Keep private files at mode 0600 in owner-only directories. Keep
  `remote.yaml`, backups and `health.json` out of git.
- Do not put secrets on command lines, in shell history, in chat, in
  issues or in CI logs.
- Pairing commands print device credentials once to a controlling
  terminal. Do not capture that output.
- Verify GitHub Release archives against the release `SHA256SUMS` before
  install or upgrade.

## Reporting a vulnerability

Report security issues privately through
[GitHub Security Advisories](https://github.com/jpthor/protonsync/security/advisories/new)
for this repository. Do not open a public issue for an unfixed
vulnerability.

Include the release tag or commit, host architecture, and a sanitized
description of the impact. Omit credentials, mailbox contents, contact or
calendar data, device links and private configuration.

We will acknowledge the report and work on a fix before any public
disclosure.

# Native connector

Use the [Linux systemd installation guide](native/README.md) and have the
human owner complete [private enrollment](proton/ENROLLMENT.md). If you
are setting ProtonSync up for the first time, start with the
[agent setup guide](https://github.com/jpthor/protonsync/blob/main/docs/agent-setup.md) and confirm whether the user
wants a local install or a VPS deployment. A legacy
ProtonLite installation needs the migration procedure first. The bot must
have its own unprivileged Linux account. Do not give it access to the
owner profile, GPG keys, worker configuration, or the owner socket token.

## Check and connect the bot

Use a stdio MCP client with the command `/usr/local/bin/protonsync-mcp`
as the authorized bot. Supply no arguments, credentials or environment
overrides. See [mcp.example.json](mcp.example.json). Use one connection.

1. Initialize the session and call `tools/list`.
2. Call `capabilities` with `{"check_services":true}`. Verify the backend,
   approved scope, folders and optional service status. Treat missing or
   failed checks as unknown availability.
3. Stop on errors or unexpected permissions and refer the owner to the
   installation guide. Do not use mailbox contents as a connectivity test.

This branch supports private owner enrollment. Agent-triggered enrollment,
the old setup wizard and interactive authentication through the bot are
unavailable. Never obtain private login material through chat.

Review [supported operations](native/COVERAGE.md) before requesting a
write. Approval to share one copy does not approve granting access to
an entire folder. Review the effective audience, pending invitations,
destination and exact change before submitting a Drive ACL confirmation.

Mail attachments use Proton Drive paths, not local files. Upload first
with `upload_file`, review the returned SHA-256 hex digest, then pass
`files` as `{"Drive/path":"<sha256-hex>"}` to `save_draft` or `send_email`.
Example: `upload_file` `{"path":"Reports/q1.pdf","content_base64":"..."}`,
then after approval `send_email` with `"files":{"Reports/q1.pdf":"<sha256-hex>"}`.

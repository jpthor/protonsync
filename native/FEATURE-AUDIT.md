# ProtonSync capability audit

> Historical baseline. See [current features and remaining limits](FEATURES.md) and [the current tool inventory](FEATURES.csv) for the implementation after this audit.

Reviewed against `5683c68` plus this local patch. The [tool inventory](FEATURES.csv) contains every advertised tool, its inputs and defaults, the server's read-only hint and the grants whose removal hides it. Discovery, successful execution and support in the Proton apps are three different checks.

## Decisions for the operator

1. **Check the phone calendar date range before trusting a green dashboard.** Family onboarding writes two absolute UTC dates, seven days before enrollment and 23 days after. A gateway can stay healthy while later events are absent. A synthetic write with full phone permissions outside the configured window returned HTTP 409, including after restart. The same issue can affect long events crossing a boundary. Check only `start` and `end` in the affected slot's DAV configuration locally. Never paste the config or a private profile. This audit did not inspect production.
2. **Keep the existing dates and journals intact during diagnosis.** Dates participate in the journal binding. Changing dates or dropping rows can invalidate tokens or tell a phone to remove records. Fix this with paged inventory, stable identities, overlap deduplication and explicit migration. Require a future event, a boundary-spanning event, a recurring exception and a historical event to survive two refreshes and restart. Verify zero unrelated contact or event deletions. [Onboarding](../proton/authenticated/web_publish.blood) · [Binding](../dav-blood/config.blood) · [Write check](../dav-blood/mutation.blood)
3. **Review the actual connection used by the bot.** Compare its tool list, sender, folder and calendar selections against the inventory. A service probe checks access to one endpoint. It cannot establish write access, message decryption, complete sync, successful delivery, effective sharing rights or pairing state. A phone credential covers DAV only.
4. **Treat writes with uncertain outcomes as pending.** Inspect the source and destination before retrying. A replacement, recursive copy, invitation, group edit or batch operation can have several provider steps. A retry may duplicate or destroy data.

## What the full presets expose

The offline worker advertised 93 tools with all four native services and 75 with all four family services. The baseline counts before this patch were two lower. An optional fully enabled SimpleLogin connector adds 13 native tools for 106 total. The count includes capabilities and three invitation tools. Those invitations still require issuer configuration and the appropriate workflow. This compares synthetic configurations with an approved sender and all six standard mail folders. A real account can expose fewer tools.

| Native capabilities missing from the family preset | Tools |
| --- | --- |
| Mail filtering and historical filing | `list_filters`, `save_filter`, `delete_filter`, `manage_filter`, `preview_filter_matches`, `backfill_filter` |
| Scheduled delivery | `schedule_email`. Delayed reply-all also needs this grant. |
| Calendar administration | `calendar_access`, `set_calendar_preference`, `list_calendar_shares`, `manage_calendar_share`, `respond_calendar_share` |
| Drive publication and audience | `list_share_destinations`, `list_shared_files`, `share_file`, `unshare_file`, `list_drive_acl`, `manage_drive_acl` |

These 18 differences need explicit enrollment and owner policy support to offer them remotely. No grants were widened. Some tools need more conditions than the grant column indicates. For example, `save_contact` also needs create permission for a new card, file replacement needs the complete tree write scope, and a scheduled reply requires a sender and an additional grant. Generic `delete_resource` currently depends on Drive tree permissions even for contact, group or calendar targets. Prefer the service-specific delete operation where available. The worker and owner should agree on target-specific checks before that dependency is removed.

[Discovery policy](../blood/policy.blood) · [Routing](../blood/routes.blood) · [Owner dispatch](../proton/authenticated/main.blood) · [Family preset](../proton/authenticated/web_publish.blood)

## Mail and attachments

| Task | Working surface and remaining limits |
| --- | --- |
| Find a message | Unread, sender or subject search, paged header search, selected folder plus Sent thread view and bounded decrypted body search. Use the continuation fields. The general search limit is 50, full-text batches are ten. No single global mailbox index, cross-folder conversation mutation or attachment-content search. |
| Inspect identity and routing | **Added** `read_email_headers` with folder and opaque message handle. Exposes sender, subject, reported Reply-To, Return-Path, Message-ID, up to 12 Received lines, six Authentication-Results fields and eight DKIM domains. Simple per-hop SPF, DKIM and DMARC claims are hints. Complex or abbreviated lines can lack parsed claims. Flags can be unavailable. Spam folder membership is separate. No raw MIME, arbitrary headers, Bcc, full signatures, ARC verification or scoring engine. |
| Read body and reply | Bounded plain text and HTML-to-text, reply by reference, reply-all review, text forward and reconstructed message attachment. No original byte-for-byte EML export or rich HTML composer. Review recipient expansion carefully. Reply-all expects a scalar parsed Reply-To and can reject array forms or fall back to Sender when parsed headers are missing. The new evidence reader does not change recipient selection. |
| Compose or draft | Approved sender, subject, body, one recipient list of up to 25, optional file map. No separate Cc/Bcc inputs, draft ID to edit an existing draft, signature editor, expiry control, undo send or cancellation tool for scheduled messages. Scheduled send and reply-all lack the file map. |
| Find attachments | **Added** `list_attachments` under the attachments grant. Lists one-based numbers, names, MIME type, disposition and reported size independently of body access. Up to 512 entries. The provider size can differ from the decrypted size. No stable content ID for inline images. |
| Read or download | `read_attachment` accepts UTF-8 plain text, CSV and calendar data with a 12,000-character preview. `download_attachment` returns base64 and SHA-256 for supported sizes. A binary PDF can be downloaded, but there is no PDF, Office, OCR or archive extraction tool. The owner applies 5 MiB checks to reported size and decoded bytes. |
| Save or attach | `save_attachment` creates a new Drive file using a generic MIME type. Outgoing `files` maps approved Drive paths to reviewed SHA-256 digests. Up to ten file entries and a combined 5 MiB budget counting encoded data and body. Base64 alone reduces the available raw payload to about 3.75 MiB. No direct local-path upload to the composer, stream, inline image placement, or attachment rename/edit in a received message. See [Proton Mail attachments](https://proton.me/support/attaching-multiple-documents-to-a-message). |
| Organize | Read/unread, flag/unflag, archive, Spam, Trash, move to folder or apply a label via copy. No general label removal, snooze, arbitrary bulk tagging or permanent single-message purge. Empty Spam and Trash use separate confirmation workflows. |
| Folders and rules | `save_folder` creates or renames a top-level folder or label with its prefix. No hierarchy creation, reparenting, deletion or color choice. Native rules support reviewed create, replace, pause, resume, reorder, delete and bounded filing. No unrestricted Sieve editor. |

Header evidence is untrusted. An apparent pass can be supplied by a sender. Never use it to approve an invitation or to authorize an action. See [Proton's message model](https://github.com/ProtonMail/WebClients/blob/main/packages/shared/lib/interfaces/mail/Message.ts#L56-L105), [flag definitions](https://github.com/ProtonMail/WebClients/blob/main/packages/shared/lib/mail/constants.ts#L21-L25) and [RFC 8601 section 7](https://www.rfc-editor.org/rfc/rfc8601.html#section-7).

[Evidence handling](../proton/authenticated/message_headers.blood) · [Transfers](../proton/authenticated/outgoing_files.blood) · [Reply review](../proton/authenticated/outgoing_review.blood) · [Folder actions](../proton/authenticated/filing.blood)

## Drive

| Task | Working surface and remaining limits |
| --- | --- |
| Inspect | **Changed** listing and search expose relative path, name, file or directory, provider bytes, MIME type and created/modified epoch when supplied. Edit handles depend on grants and revision availability. Download provides plaintext digest. Missing dedicated stat, quota, recursive sizes, owner and modifier history, permission inheritance and editable metadata fields. |
| Search | Name search only. Listings page by 50. Recursive search defaults to ten folders, allows 50 and returns up to 100 matches. Check truncation. No resume cursor for the recursive walk, file contents, date or MIME filters. |
| Create and edit | Upload nonempty text or base64. Reviewed replacement moves the old link to ProtonSync Versions, then writes a new link. **Added** a specific error if the second step fails. Verify the old copy and destination. No atomic in-place patch, append, resumable upload, collaborative document editor or guarantee that links and sharing survive replacement. |
| Transfer | Upload and download have 5 MiB bounds, with provider size also checked on download. Copy a file with the digest from download. No general large-file stream, directory archive or sync client. |
| Rename and move | `rename_file` uses file ID and new leaf name. `move_file` and `move_directory` use a reviewed ETag and destination path. Folder rename is a move within its parent. No case-only rename, automatic overwrite, cross-account or arbitrary cross-share moves. |
| Directories | `create_folder` and `create_directory` overlap. Recursive copy plans up to 100 descendants plus the root. A failure after creation can leave a partial destination. No resumable plan, rollback, batch move or recursive merge. Permanent directory removal has a separate confirmation path. |
| Trash and restore | `trash_file` uses provider Trash. `trash_drive_item`, `list_drive_trash` and `restore_drive_item` operate on the private ProtonSync Recovery folder. They cannot generally enumerate or restore the provider Trash. Keep these workflows separate. |
| Versions and sharing | Snapshot, list and restore operate on application-managed copies. They do not expose [Proton Drive's native revision history](https://proton.me/support/version-history). Native sharing publishes a copy to a configured destination. ACL tools operate on approved destinations. No general public-link creation, password, expiry, arbitrary file/folder sharing, or recall of downloaded data. |

[Tree operations](../proton/authenticated/drive_management.blood) · [Metadata](../proton/authenticated/drive_ops.blood) · [File transport](../proton/authenticated/drive_transfer.blood) · [Versions and sharing](../proton/authenticated/drive_copies.blood)

## Contacts

| Task | Working surface and remaining limits |
| --- | --- |
| Find everyone | `list_contacts` and `search_contacts` query the email index. **Reproduced** an empty email index alongside a phone-only record. Use `list_contact_records` with 500 handles per page and revision hints, then read individual cards. Optional export pages of 50 can repeat or miss cards. Reconcile against the inventory before inferring removals. |
| Find by phone | No direct search by phone, company, address, birthday or note across decrypted cards. An index built from authorized records could support lookup without rewriting anything. Keep all original telephone values unchanged. |
| Add | `create_contact` requires name and email. Use `save_contact` with a complete vCard for phone-only records. `create_contacts` accepts up to 100 cards. No direct [CSV/VCF file import wizard](https://proton.me/support/adding-contacts), column mapping, dry-run conflict plan or resumable import job. |
| Edit and rename | Typed updates support name, emails, phones, organization, title and note with snapshot checks. More fields can require a full vCard read and guarded replacement with the same UID. No independent photo API or typed patch for addresses, birthdays, relationship fields or arbitrary labels. Test preservation of custom fields and photos before using the full-card path. |
| Groups | List, save, rename, replace membership and delete an empty group. Membership uses email identities and has a 500-member write limit. A phone-only record cannot be treated as an email group member. A multi-step membership update can stop partway. |
| Deduplicate | **Fixed** `find_duplicate_contacts` pagination in MCP. The owner already supported offset and limit. Only matching email groups are detected. At most 50 handles per group are returned even if the count is higher. No fuzzy name, company or phone match. Reviewed batch merging accepts up to ten pairs. |
| Delete and recover | Individual deletion requires a reviewed snapshot. Batch merge snapshots and undo exist. No general deleted-contact browser, arbitrary restore point or atomic account-wide rollback. A duplicate DAV UID can make a card read-only. Never infer that a missing export entry should be deleted. |

[Contact operations](../proton/authenticated/contact_mcp.blood) · [Group handling](../proton/authenticated/contact_groups.blood) · [Card changes](../proton/authenticated/contact_change.blood) · [Reconciliation](../proton/authenticated/contact_inventory.blood)

## Calendar and DAV

| Task | Working surface and remaining limits |
| --- | --- |
| Select and identify | **Added** calendar display names and colors alongside selected aliases and opaque identities. Match entries by alias. The browser enrollment accepts up to 32 selected IDs. A new or shared calendar outside the selection is absent until enrolled or refreshed. Opaque identities protect against alias reassignment. |
| Query and find | MCP can request successive UTC intervals up to 31 days, with paged summaries and title search. No single unbounded history, location or description index. Phone DAV instead uses the configured absolute window described above. A returned count is a count within that scope. |
| Add, edit and rename | Guarded typed event create/update/delete and iCalendar read/save. Typed update covers title, time, location, description and attendee changes. Calendar rename, color and default are native admin actions. No general move or duplicate between calendars, bulk rescheduling, calendar creation, calendar deletion, subscription management, [ICS import](https://proton.me/support/how-to-import-calendar-to-proton-calendar) or [external subscriptions](https://proton.me/support/subscribe-to-external-calendar). |
| Recurrence and alerts | Selected recurrence rules, exceptions, UTC and supported local times, Apple metadata, display reminders and all-day events. The parser constrains combinations such as zoned overrides and all-day invitations. Up to ten personal notifications including retained ones. No blanket guarantee for arbitrary iCalendar, embedded files, audio alarms, meeting-link generation or a whole series of complex overrides. |
| Guests and sharing | Reviewed invitations, RSVP and approved account availability. Check the exact attendee and sender. Failure means unknown availability. No general directory-wide free/busy. Sharing administration is native-only in these presets. DAV grants do not confer owner rights. |
| Phone behavior | CardDAV and CalDAV expose selected contacts and events. No phone Mail, Drive or task sync through this gateway. Discovery can succeed while a REPORT or PUT fails. Inspect inner multistatus codes, changes, ETags, resource bodies and restart behavior. No actual Apple or Android client was connected during this audit. |

[Calendar selection](../proton/authenticated/calendars.blood) · [Typed events](../proton/authenticated/calwrite_typed.blood) · [Write rules](../proton/authenticated/calwrite.blood) · [Phone metadata](../proton/authenticated/calendar_phone.blood)

## Repeatable checks

Run `tests/check_features.sh` from the repository root as an unprivileged user with Blood 0.0.27, the project's Go and native build dependencies, jq, sha256sum and flock available. The command may fetch build dependencies. The provider transport is compiled against synthetic data. The worker, owner and DAV gateway are rebuilt together. It never needs a real login, message, phone or file.

* The [inventory test](../proton/crypto/feature_contract_test.go) compares the catalog against the CSV, drops individual grants to measure visibility dependencies, and checks both stdio and family HTTP routing. To accept an intentional catalog change, review the Blood catalog fingerprint and expected counts, then run `PROTONSYNC_UPDATE_FEATURES=1 tests/check_features.sh` and inspect the CSV diff. This compares discovery only. Descriptions and hints are self-reported.
* The same suite checks bounded headers, wrong folders, hidden fields, conditional metadata, calendar selection, phone-only contacts, duplicate pagination, stale file handles, file and folder operations, restricted grants and all four service probes. The [attachment test](../proton/crypto/attachment_only_test.go) decrypts synthetic bytes via each MCP transport without permission to read the email body. The [Drive test](../proton/crypto/drive_tree_test.go) verifies encrypted names and forces a partial replacement failure.
* The [phone fixture](../proton/crypto/phone_sync_test.go) uses a local HTTPS reverse proxy and socket activation. It downloads 2,978 synthetic contacts and calendars containing 1 and 11 events, exercises sync tokens and a gateway restart, and reproduces a rejected future write. The [gateway suite](../dav-blood/gateway_test.go) covers recovery, deletion reconciliation and concurrent reports.
* The local run passed 33 worker checks, 68 DAV checks and 93 top-level Go tests. Three fixture builders skip as standalone tests. They supply data to other tests. The separate mock-owner check also passed. No live Proton calls, physical phone, production Caddy, systemd, installed Linux package or account-specific grant validation were part of this run.

## Remaining work in priority order

1. **Calendar lifetime and data integrity.** Replace the fixed phone window with an explicit coverage policy and a journal migration that cannot mistake incomplete calendar inventory for deletions. Verify reads and writes across boundaries, outages and restarts.
2. **Make partial results explicit.** Surface effective per-tool limits, prerequisites, stale cursors, grant differences, expiry and coverage dates. Test each approved operation against the exact policy generated by onboarding. Include a failed grant, an expired pairing and an ambiguous provider acknowledgement.
3. **Protect edits and restores.** Distinguish provider Trash from Recovery at the point of action. Preserve MIME type when saving attachments, report partial recursive copies, add resumable transfers and expose true revision history where provider support is established. Add a preview before operating on large trees.
4. **Close daily workflow gaps.** Prioritize Cc/Bcc and draft lifecycle, reviewed reply-address consistency, real attachment round trips, complete contact lookup, moving events and configurable family admin permissions. Review each additional permission separately.
5. **Release verification.** Use an isolated test account and real target clients with authorization before claiming device compatibility. Create, read, update, move where supported, delete and verify deltas for disposable fixtures. Confirm no unrelated changes after reconnect. A provider feature documented in a web app does not establish an API or justify widening an existing grant.

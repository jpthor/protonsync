> **Legacy reference.** These instructions describe the [previous implementation](https://github.com/jpthor/protonsync/tree/1952659). The current branch uses the [native installer](native/README.md) and [private enrollment](proton/ENROLLMENT.md). Check [current coverage](native/COVERAGE.md) before using any workflow.

# Contact sync and duplicate review

Save contacts in the ProtonSync address book on iPhone or the DAVx⁵ account on Android. ProtonSync passes phone numbers through as entered. It never infers a country or adds a dialing prefix. Previous region settings are ignored.

## Review the existing address book

First make an [encrypted snapshot](BACKUP.md). Pause competing syncs. After the [connector check](CONNECTOR.md#check-and-connect-the-bot), the enrolled bot can build a private review file using the active account address. The review uses the local MCP connector. It needs contact details access, and applying decisions needs contact editing permission.

```sh
umask 077
mkdir -p "$HOME/private"
review="$HOME/private/contacts.review.json"
cleanup_contacts() {
    /opt/protonsync/venv/bin/python -I -B /opt/protonsync/protonsync_cleanup.py "$@"
}
cleanup_contacts review "$review" --account owner@example.org
```

Read the file privately. It contains names, phone numbers and matching contact fields. Do not post it or its contents in chat. The command prints a SHA-256 digest and writes no contact data to Proton. Only unique UIDs are eligible. Telephone values must match exactly, including any country code, punctuation and extension. A shared phone number or email suggests a duplicate and does not establish identity. Generate a fresh review if upgrading from a previous version.

After explicit review, select the exact item IDs to apply. Replace the digest and IDs in this example. No option bulk-approves merges.

```sh
cleanup_contacts apply "$review" --account owner@example.org \
    --approve REVIEW_SHA256 --select 1,4
```

Each merge needs confirmation that both contacts are the same person. It copies distinct email, telephone, address and URL fields to the indicated target. The source remains intact. The tool refuses overlapping actions. Review again with a new filename after making changes. Every selected contact is reread before writing, with a snapshot check at submission. If any write fails, earlier writes may have succeeded. Stop and inspect the account before a new review.

## Incremental contact refresh

The owner reads the complete contact index before every CardDAV write. In large address books it can reuse an unchanged card in memory for up to 30 minutes when the full index row matches and includes a modification or update timestamp. Cache hits do not extend that deadline. A few missing or changed revisions trigger individual reads. A cold start or many misses can still require a bulk export.

Edits and deletes also check the target directly with Proton and recheck it immediately before submission. Write validation retires the previous delivery and REPORT lease and evicts the target, even when its timestamp stays the same. The next refresh checks membership again. Decrypted cards stay in memory only.

## Calendar identity

CalDAV learns the current identity of each alias on its first upgraded start. The owner service verifies this identity during each bound calendar call. Changing the default calendar cannot silently redirect a paired device to the replacement after that baseline. Review the profiles before running `sudo protonsync-dav --device-calendars LABEL` for each device that should receive all currently configured calendars. Other pairings keep their grants and device passwords.

# Verified data deletion procedure

This is an operator-only maintenance procedure for an ownership-verified workspace deletion request. It is not an automatic deletion schedule and must never run against an unverified request. No production customer data was erased during the synthetic test.

## Scope and safeguards

The tool defaults to dry-run. Execution requires both `COWORK_MAINTENANCE=1` and the exact workspace ID repeated as confirmation. It rejects invalid identifiers, ambiguous legacy channel memory, legacy state snapshots, and separately configured connection databases rather than silently omitting them. SQL is parameterized. A failed Google token revocation blocks deletion. The tool uses Mastra's deletion API for thread memory, clears SQLite free pages/WAL, removes local task artifacts, and deletes scoped PostgreSQL rows in a transaction. A content-free tombstone records completion and must survive backup restores.

The operation covers active app records, account associations, sessions, guest grants, agent notes/history, tasks/schedules, Drive files/activity, integration intents/credentials/grants/activity, social metric observations and the product-event outbox, Slack installation settings and stored tokens, agent memory, and generated task artifacts. Another workspace must remain intact. PostgreSQL storage-page/WAL disposal is governed by storage and backup lifecycle, not by SQL DELETE alone.

## Before execution

1. Verify the requester and their authority over shared workspace content. Distinguish workspace deletion from a person's request concerning shared records. Record the exact workspace ID and approved scope in the restricted request log.
2. Inventory every active deployment replica, worker, sandbox, volume, PostgreSQL schema, external integration, identity record, backup, replica and snapshot. Stop ingress, all Cowork replicas/workers and their developer sandboxes. Confirm there is no process that can write data or process queued work. Keep all stopped until verification finishes.
3. Confirm that the environment uses the shared connection schema; the CLI refuses a separate connection database. Handle separate databases using a reviewed, coordinated erasure plan.
4. Review any legacy `state.json` snapshot and migrate or remove it under the same authorization before erasure. Never leave an import snapshot that could resurrect data.
5. Revoke external Slack/Meta/GitHub/SSH credentials and any user-authorized sessions as appropriate to the approved scope. The tool revokes Gmail refresh tokens and removes tracked workspace-owned Composio credentials before removing local records. Supply the correct Composio project key securely in the maintenance environment if the dry run reports social credentials, and verify provider-side revocation separately for integrations that do not support it programmatically. A workspace deletion does not authorize deleting unrelated identity-provider accounts or content on the user's source services.
6. If PostHog export is configured, identify the exported workspace events and scoped person/group records in the authorized project. Coordinate their erasure with the PostHog operator and retain confirmation. The local deletion command clears the PostgreSQL outbox and social observations.
7. List backups and snapshots containing the workspace, their owners and expiry. Retain an independently stored deletion tombstone. Do not call backup deletion complete without evidence. If an old backup is restored, replay all later deletion tombstones in isolation before enabling traffic.

## Dry run and execution

Use the same release image in a one-off maintenance container, with the production state volume and required database/encryption configuration supplied securely. The ordinary application entrypoint must not run. Never paste secrets into a terminal command, report or request log. The maintenance container should run as the normal application user.

```sh
# In the maintenance container. The ID must come from the verified request.
node src/security/delete-workspace.ts WORKSPACE_ID
# Only after reviewing the dry run and verifying all app writers are stopped:
COWORK_MAINTENANCE=1 node src/security/delete-workspace.ts WORKSPACE_ID WORKSPACE_ID
```

On failure, keep the application stopped and resolve the error before retrying. Cross-store erasure is intentionally retryable; SQLite/file erasure may already have occurred before a PostgreSQL rollback. Do not restore erased data to recover a failed job.

## Completion evidence

- Save the count-only command result and content-free tombstone to the restricted request log.
- Repeat the dry run: target workspace/accounts/credentials/memory/artifacts must be absent. Confirm another workspace still works with synthetic or owner-approved checks.
- Verify source-provider revocation and identity deletion separately when included in the approved request.
- Verify all active volumes, sandboxes, legacy snapshots, backup expiry/purge and restore-tombstone handling. Retain only the minimum audit metadata allowed by the published policy.
- Resume traffic only after all checks pass. Tell the requester what was erased and clearly identify any legal retention or backup expiry, with actual dates rather than an invented guarantee.

## Automated proof

`TEST_DATABASE_URL=... npm test` includes a disposable two-workspace test that exercises dry-run, missing confirmation, failed provider revocation, successful erasure, repeat execution, and preservation of the other workspace. It never accesses a real mailbox. This proves the active-store mechanism, not external provider retention or historical backup disposal.

# CASA control implementation notes

## Dependencies

The app's Go module minimums include Encore-injected dependencies. Do not remove them merely because `go mod tidy` considers them unused by source imports. Release CI scans the compiled Encore executable before building/publishing the production image, and audits npm dependencies. The archiver-specific readdir-glob override uses the patched minimatch major; its compatibility is covered by an archive smoke check. Revalidate the override on upstream upgrades.

## Sessions

Browser authentication requires a verified Clerk signature, the configured authorized party, a session ID, issued/expiry claims with a positive lifetime no greater than 24 hours, and a currently active Clerk session matching the subject. Session status is fetched with a bounded timeout on each request and fails closed on provider errors. This makes provider-side logout/revocation effective even before the short-lived JWT expires. This adds a Clerk API dependency and per-request latency; do not cache successful results without documenting the revocation window.

The Account security settings entry opens Clerk's account management, including active sessions. Logout clears the stored Cowork invitation token before Clerk sign-out and again after provider revocation, then replaces the document at /conversations. This prevents Clerk hash routing from restoring an old invitation URL and removes the previous workspace from client memory. Theme preference is not sensitive and is retained.

The Account security page also provides an authenticated "Sign out other devices" action. Its server-side endpoint lists only the current subject's sessions, revokes other active sessions and keeps the current device. HTTP tests reuse the same unexpired cookie before and after revocation to verify denial. Password-change/reset behavior itself remains owned by Clerk; this explicit termination option does not claim automatic revocation on password change.

## Administrator MFA

`COWORK_REQUIRE_ADMIN_MFA=1` gates workspace-admin operations and integration credential changes on a verified Clerk second factor. Slack's administrator context follows the same check. Tests cover allow/deny cases. The flag must only be enabled after the production provider supports MFA and administrators have a viable enrollment/recovery path.

As of 2026-11-29, Clerk's production MFA is blocked on the current Hobby plan. The owner explicitly chose to retain the current plan, so production MFA enforcement is NOT enabled and CASA administrator MFA is NOT closed. There is no bypass claim that a normal social login is sufficient evidence of MFA. Deployment of this code does not change the Clerk plan.

## Deletion

See data-deletion.md for the maintenance workflow, synthetic test, external revocation, and backup-restoration requirements. Channel memory IDs now contain a workspace prefix while retaining per-conversation isolation. Previously hashed unscoped channel memory is rejected by the deletion tool until attributed; a metadata-only production inventory found no such records before this release.

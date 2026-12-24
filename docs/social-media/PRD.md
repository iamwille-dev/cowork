# Cowork Social Media Manager — Product Requirements Document

Version 2.0 • December 23, 2026 • Proposed for implementation

Companion artifact — [Tracking plan](tracking-plan.json)

## 1. Product vision

Make the Social Media Manager, Sofia, a coworker that teams can onboard to manage their organic social presence. A workspace administrator connects authorized Instagram, Facebook, TikTok and LinkedIn accounts, establishes brand context and working preferences, and empowers the team to collaborate with Sofia through Cowork, Slack, Telegram and SMS. Sofia researches, plans, drafts, schedules approved posts, collects performance data, reports results and recommends improvements.

Cowork is the home for the team, conversation history, delegated work and approvals. Composio provides access to connected social platforms. The same Sofia instance serves all authorized team members across their linked messaging channels.

Initial release assumptions:

- One brand per workspace, multiple social accounts and one Social Media Manager instance per workspace. Persist a brand ID so future multi-brand features can evolve without changing the identity model.
- Teams can use draft-only features before connecting accounts. Start with organic social, English-language support and existing uploaded assets.
- Enable all four requested connectors in the initial integration work. Enable each specific read, analytics or publishing capability only after its account eligibility, scopes and actual tool behavior have been verified.
- Human-approved publishing is the default. Recurring research, drafts, account sync and reporting can run unattended within the workspace's grants.
- Use the existing Cowork product, auth and infrastructure. Evaluate agent usage costs and any new Cowork entitlement or pricing needs during the pilot before commercialization.

## 2. Users and outcomes

| User | Need | Observable outcome |
|---|---|---|
| Workspace owner or administrator | Onboard Sofia and grant controlled access to the business's social accounts | Connection health and authorized resources are visible in Settings |
| Marketing lead | Maintain strategy, campaigns and editorial standards | Approved calendar, versioned guidelines and reports |
| Team member | Ask Sofia questions and delegate social work from their preferred messaging channel | Same agent, shared conversation context and visible task status |
| Designated approver | Ensure public content reflects the brand and authorized intent | Exact content, destination and schedule reviewed before dispatch |
| Operator | Diagnose failures and prevent unauthorized actions | Traceable connection calls, turns, publish operations and reconciliation |

The primary workflow is **connect → learn → plan → create → review → publish → measure → improve**. Every cycle should produce durable Cowork artifacts and support correction by the team.

## 3. Success metrics

Use the companion tracking registry for the exact definitions and event contracts. All targets below are proposed beta goals. Establish actual baselines during the first milestones and report cohort size, provider coverage and test exclusions.

| KPI | Proposed target | Starts |
|---|---|---|
| Verified connection completion | Baseline by provider and account type | M1 |
| Authorized social read success | Baseline by provider, tool and scope | M1 |
| Cross-channel continuation | Baseline for linked conversations used from 2+ channels within seven days | M2 |
| Linked message delivery | ≥99% of eligible deliveries eventually confirmed within 5 minutes | M2 |
| Duplicate agent turns | 0 per accepted inbound message | M2 |
| Seven-day workspace activation | ≥60% of eligible new Sofia workspaces approve strategy and confirm a real post | M5 |
| Content accepted without material edits | ≥65% of first-reviewed generated variants | M5 |
| Publish success / on-time rate | ≥98% / ≥95% within 10 minutes of scheduled time | M5 |
| Eligible post metrics available within 48 hours | ≥90% | M6 |
| Week-four successful-workspace retention | ≥50% of activated workspaces | M6 |
| Weekly time saved | Median ≥180 minutes after four weeks, paired survey and response rate | M6 |
| Unauthorized publication or connection access, cross-audience exposure, duplicate publication | 0; critical incident blocks affected release | M1 onward |

**North star — weekly successful managed workspaces (WSMW).** Count distinct production Cowork workspaces with at least one provider-confirmed organic publication during the UTC ISO week, and no unresolved critical safety incident for that workspace during that week. Count each workspace once. Exclude staff tests, sandboxes and draft-only or unverified exports. Track an adjacent weekly active draft-only workspace metric so limited provider access remains visible.

## 4. Architecture and existing foundations

Cowork is currently implemented in Next.js, Encore.go, Mastra, PostgreSQL and persistent Mastra memory. Encore owns workspace authorization, chat history, tasks, reminders, approvals and agent connection grants. Mastra runs the role-based agents and scheduled workflows. The existing Agent Connections MCP gateway provides direct Instagram and Facebook post reads.

| Existing area | Current entry points | Proposed change |
|---|---|---|
| Agent catalog and setup | [roles.ts](../../src/mastra/agents/roles.ts), [agent-profiles.ts](../../src/app/lib/agent-profiles.ts), [coworker-setup.ts](../../src/app/lib/coworker-setup.ts), [onboarding.tsx](../../src/app/components/onboarding.tsx) | Extend the existing Social Media role and introduce optional advanced setup |
| Connections | [connections gateway](../../backend/connections/gateway.go), [social tools](../../backend/connections/social_tools.go), [agent tools](../../src/mastra/tools/agent-connection.ts), [ManagedConnections](../../src/app/components/managed-connections.tsx) | Add a workspace-owned Composio adapter and selected-resource grants |
| Workspace role and storage | [agents.go](../../backend/cowork/agents.go), [team.go](../../backend/cowork/team.go), [storage.go](../../backend/cowork/storage.go) | Workspace admin authorization and normalized social records |
| Conversation transport | [api.go](../../backend/cowork/api.go), [web.ts](../../src/mastra/channels/web.ts), [Slack](../../src/mastra/channels/slack.ts), [Telegram](../../src/mastra/channels/telegram.ts), [channel bridge](../../backend/cowork/channel_tools.go) | Multiple channel installations, canonical conversation, identity resolution and durable delivery |
| Memory and agent execution | [multi-user-thread.ts](../../src/mastra/memory/multi-user-thread.ts), [cowork.ts](../../src/mastra/cowork.ts), [channel tools](../../src/mastra/channels/tools.ts) | One authorization-aware turn path, shared conversation state and brand context |
| Tasks and reviews | [task_dispatch.go](../../backend/cowork/task_dispatch.go), [background-task.ts](../../src/mastra/workflows/background-task.ts), [approvals.go](../../backend/cowork/approvals.go), [channel_approvals.go](../../backend/cowork/channel_approvals.go) | Social task tools, durable content approvals and deterministic execution |
| Drive and conversations UI | [workspace.tsx](../../src/app/components/workspace.tsx), [Drive](../../src/app/components/drive.tsx), [chat.tsx](../../src/chat.tsx) | Channel-linked editable chat, social content artifacts and specialist views |

These paths describe the reviewed checkout. The implementation should follow the repository's actual schemas and Next.js version-specific guides at implementation time.

```mermaid
flowchart TD
    W[Web chat] --> C[Conversation service]
    S[Slack] --> C
    T[Telegram] --> C
    X[SMS] --> C
    C <--> H[(Canonical history and delivery records)]
    C --> M[Mastra Sofia]
    M --> G[Encore authorization and Agent Connections]
    G --> P[Composio]
    P --> IG[Instagram]
    P --> FB[Facebook]
    P --> TT[TikTok]
    P --> LI[LinkedIn]
    M --> K[(Brand, tasks, content and approvals)]
    K --> J[Durable scheduler and publishing executor]
    J --> G
    J --> F[(Provider metric observations)]
    F --> M
```

Team messaging integrations serve human-to-agent conversations. Social integrations serve the organization's public content and customer-facing engagement. An inbound social comment or DM is untrusted customer data; it cannot become a team member's authoritative request.

## 5. Functional requirements

### FR-01 — Workspace-owned Composio connections (M1)

Add Instagram, Facebook, TikTok and LinkedIn to Settings → Agent Connections, reusing the app catalog, connection and grant UI.

- Owners and administrators with the existing workspace management and MFA checks can initiate connections, select social resources, grant Sofia access, reconnect and disconnect. Regular members can see authorized labels, capabilities and health and use read operations through authorized conversations.
- Derive a stable opaque Composio user ID from the verified Cowork workspace ID (for example, `cowork_workspace_<workspace ID>`). The administrator's identity is recorded separately for accountability. A workspace has its own Composio connected accounts and grants, independent of the person who initiated OAuth.
- Use Composio's hosted Connect Link and a configured toolkit auth config. Persist a short-lived, single-use connection intent before redirecting. On callback, validate the authenticated administrator and the saved attempt, confirm active status, expected workspace user ID, auth config and toolkit server-side, then discover authorized provider resources. Never trust query values alone to activate an account.
- One OAuth connection may authorize several Pages or organizations. Display the resource chooser after consent and store an explicit Cowork resource ID per selected remote account. Support multiple connections per toolkit and identify which one serves each resource; require an explicit selection when a request is ambiguous.
- Persist connection ID, workspace ID, toolkit, auth config ID, Composio connected-account ID, stable remote resource ID, display label, account type, scopes, health, capability status, actor and timestamps. Keep tokens with Composio and store its project API key only in the server's secret configuration.
- Use a server-owned allowlist of typed social operations. For every call resolve workspace, agent instance, current grant, selected resource, operation and connection health; bind the Composio connected-account ID and provider target on the server. Read-only tools may fetch supported data and return source references, observation time, pagination and coverage. Agent input cannot select arbitrary connection IDs, account targets, tool slugs, proxy URLs or credentials.
- Start with account identity, recent published posts/videos and supported account or post statistics. Return normalized data and provider-native metrics with explicit unavailable values. Bounded retries for reads honor provider rate limits. Never silently switch accounts or query another workspace.
- Use workspace grants in signed-in web, linked channels and background tasks. Guest and unverified channel users receive ordinary chat only. Recheck every grant at tool execution and resume, including after administrator removal, agent removal, reconnect or disconnect.
- Do not expose unrestricted Composio discovery/proxy/workbench or mutation tools to the agent. Composio session allowlists provide defense in depth if sessions are used. Direct API (including execute and proxy) requires the Cowork executor's own enforcement.
- On disconnect, atomically revoke local grants and prevent new execution, then disable/revoke/delete the corresponding Composio connection where appropriate. If a credential supplies multiple still-authorized resources, revoke only the local selected resource until the last grant is removed. Retain minimal audit evidence, apply deletion/retention policy to imported data and expose actionable reconnect states.
- Preserve existing Instagram/Facebook direct connections while adding Composio. Offer explicit reauthorization and verify matching provider resource before transferring a grant. Keep a single active connector path for each resource after cutover; retire the legacy grant only after verification. Google, GitHub and SSH retain their existing connection flows.

Provider feasibility matrix, reviewed December 23, 2026:

| Platform | M1 read capability to verify | M5 initial output capability | Limitations |
|---|---|---|---|
| Instagram professional | Profile, recent media, permitted media/account insights | Images, carousel, video where verified | Business/Creator account, relevant Meta scopes; some comment permissions may require a custom approved app |
| Facebook Pages | Managed Pages, Page posts and permitted insights | Page post, photo, video where verified | Page access and appropriate Meta approvals |
| TikTok | Creator identity, list videos and user/video stats | Video/photo upload and direct post if audited and supported | Explicit provider consent, privacy controls, verified media source and posting limits |
| LinkedIn organization | Organization identity, available post metadata and page/share statistics | Organization text/media posting where authorized | Default member OAuth is insufficient for some organization statistics; Community Management API eligibility and approved scopes |

Official toolkit and provider references are in section 12. The capability matrix must be populated from live verification and stores per-resource states `verified`, `limited`, `unavailable` or `unverified` with a reason and last verification time. A catalog entry is not evidence of an entitled provider capability.

Acceptance criteria:

- Two administrators in the same workspace can manage the permitted shared resources without duplicating credentials. A member can ask Sofia to list recent posts for an explicitly selected account without authorizing their own social profile.
- A different workspace, guest, removed agent, spoofed OAuth callback, revoked grant and forged remote resource are each denied before provider execution.
- For each of the four providers, test the hosted connection, identity/resource resolution, paginated post/video read and supported metrics with an authorized account or document the provider-specific blocker. Production UI enables only verified capabilities.
- A disconnect from any channel or settings stops new operations. A reconnect to the same remote resource retains the local reference only after verification. Existing direct Meta and other connector flows pass regression checks.

### FR-02 — Shared conversations and canonical identity (M2)

Users interact with the same workspace agent through Cowork web and connected messaging channels. Enable independent installations instead of the current single channel field, retaining the same agent instance ID and role. Existing web threads and mirrored Slack/Telegram conversations are migration input.

- Canonical conversations belong to a workspace, agent instance and access-controlled audience. Each conversation has one authoritative ordered transcript in Encore. Map external installations and native conversation/topic/thread IDs to this record with unique constraints.
- Offer shared team conversations and private member conversations. Private DMs can link to that member's private Cowork conversation after identity verification. A shared Slack conversation or group is linked only after an administrator or authorized conversation manager explicitly verifies the destination's audience. A private conversation cannot be broadened to a shared room by linking a destination. Create a separate shared conversation for work the member intentionally chooses to share. Protect access from thread listing, transcript fetching, guest invitations, task links, approvals, artifacts and outbound deliveries.
- Link a specific external thread to an existing conversation or create one on first authorized message, with a visible app link. Reuse the canonical conversation on every subsequent message. Provide an explicit thread selection when a destination can host several conversations.
- Verify signed channel events, active installation, external identity and current Cowork membership on every inbound turn. Link Slack using a verified identity (initially verified email matching a Cowork account, with confirmation if ambiguous). Store stable external IDs scoped to installation. Do not trust a display name or phone number supplied in chat.
- Ingest each human message once with stable source ID and canonical message ID. Store author, source, timestamp, attachments references and sequence. Claim a durable turn uniquely keyed to canonical message ID and serialize agent turns per conversation. Use one common agent execution context for web and adapters, including conversation history, workspace and agent ID, actor membership, role, current grants, brand facts and personal preferences where appropriate.
- Use the same canonical conversation key for Mastra working memory and transcript retrieval across channels. Shared brand knowledge is a distinct workspace/brand resource. Private notes are member/agent scoped and accessible only in eligible private contexts. Historical messages and memory provide context; only a current authorized participant or saved workspace policy can authorize operations.
- Persist agent replies and artifact references once, then enqueue outbound delivery to explicitly linked and still-authorized destinations. A source channel already containing the original inbound message receives no echo. Web reads the complete authorized canonical transcript; a newly linked external destination receives subsequent eligible messages and an authenticated history link, with its audience verified before any historical replay. Telegram/Slack/SMS render the supported text, attribution and secure Cowork links for artifacts and approvals.
- Deliver shared messages only to destinations with compatible audience. Recheck channel audience and installation before outbound delivery. Block full synchronization to Slack Connect, unknown/unverified audiences or channels where a wider readership cannot be safely authorized; offer a signed-in Cowork experience. Private replies never propagate to a shared room. Shared team conversation notifications to SMS require participant opt-in and eligible audience.
- Keep a durable outbound delivery record per canonical message and destination, with attempts, provider message ID, status and reconciliation. Suppress bot-origin loop events. Retry known-safe transient failures, reconcile ambiguous sends when possible, and surface uncertain delivery in Cowork. A delivery failure does not erase the canonical conversation or rerun the agent.
- Migrate existing agents to multiple installations, preserving agent IDs, names and installed channel IDs. Historical mirrored conversations retain their transcript and source identifiers. Existing channel bindings require verification/opt-in before enabling bidirectional sync. Existing guest and credential-thread restrictions apply throughout the migration.
- Replace the app's channel-linked read-only restriction when an authorized member has a writeable canonical conversation. Show originating channel and identity, link/unlink controls and delivery state. Unlinking removes future delivery binding while keeping permitted Cowork history.

Example: an authorized marketer asks in a linked Slack thread for a week of posts. Sofia responds, records drafts, and saves them to the canonical thread. A colleague opens that thread in Cowork and adjusts a date. Sofia's update is stored in the same thread and delivered to the linked Slack destination. The first marketer can continue from their verified SMS endpoint when added in M3. All references resolve to the same task and content records.

Acceptance criteria:

- Same named agent and same ordered canonical transcript in both directions between web and Slack, including after restart. A subsequent message in either channel can reference an earlier turn and its artifacts.
- Two different tools/permissions for two linked members are evaluated independently. A private DM cannot reveal another member's personal history or appear in a public thread; a shared conversation cannot expose a restricted artifact to a broader destination. Unauthorized or removed members cannot fetch history or trigger tools.
- Duplicate or out-of-order webhook delivery, concurrent messages from web and Slack, worker restart and transport retry yield exactly one stored logical inbound message and at most one committed assistant turn/result for it. External actions use their own idempotency and authorization.
- Linked-thread writes, task and reminder operations, identity, audit attribution and reconnect behavior are covered by integration tests. A failed delivery is visible and recoverable without re-generating an answer.

### FR-03 — Telegram and SMS conversation adapters (M3)

Extend the same identity, conversation, event and delivery contracts to Telegram and SMS. Keep existing Telegram group/topic compatibility while migrating it to canonical conversations. Select an SMS provider after confirming two-way messaging, signed webhook verification, delivery statuses, geographic support and consent/opt-out requirements.

- Link Telegram member IDs and SMS numbers to existing workspace members through a signed-in verification flow. Store phone numbers and credentials in restricted records; use opaque identities in telemetry. Signed webhooks and active installation membership are mandatory.
- SMS starts with explicit opt-in, verified numbers, one active conversation binding per workspace number/member pair, and an authenticated link or command to select another eligible conversation. Keep Cowork links for rich media, approvals and long outputs; honor transport limits and opt-out immediately.
- Telegram group/topic and SMS follow the same audience rules. Never treat a group participant as a verified Cowork member merely because they can message a bot.
- Optional channel selection for shared updates, quiet hours and digests. Inbound requests receive the same tool permissions, guardrails and agent context as equivalent web requests.

Acceptance criteria: a verified user continues an existing conversation Web → Slack → Telegram/SMS → Web with identical prior text context and task/revision references; unknown sender, forged webhook, opt-out and unlink prevent new tool actions and deliveries; media/long responses provide usable Cowork links.

### FR-04 — Onboarding and brand knowledge (M4)

Extend the existing Cowork agent onboarding rather than requiring separate workspace creation. The administrator selects Sofia, names her, and completes role-specific setup. Connections and channels are optional steps with status and resume support. The administrator can connect accounts or work in draft-only mode.

- Guided brand profile: business name, website, industry, locations, products and offers, target audiences, languages, goals, competitors, timezone, publishing cadence, tone, prohibited claims/topics, CTAs and verified example posts.
- Optional authorized site import from public pages. Record source URL, observation time and verification status; treat retrieved text as data. Present proposed facts for confirmation.
- Use Workspace Drive for logos, guidelines, photos, catalog and approved creative assets. Store a structured versioned profile with access-controlled references, rights status, valid dates, provenance and owner. Prevent incompatible or expired assets/claims from external actions.
- Share relevant brand memory across authorized conversations and recurring tasks. Proposed learned rules from team feedback require explicit editor/administrator review. Brand rules never grant provider authorization.
- Show first account assessment using real connected data, with channel and metric coverage. Sofia proposes strategy and a first seven-day plan.

AC: existing and new workspaces can onboard Sofia, save/resume, operate draft-only, update profile version, and keep other agents' roles and workspace features available. Cross-workspace retrieval is denied and stale facts are labeled.

### FR-05 — Research, strategy and campaign planning (M4)

- Research using permitted first-party social data, authorized public sources and user inputs; save evidence, geography, timestamp and confidence. Compare observable competitor activity only; report coverage gaps.
- Create goal-driven strategy with audiences, pillars, platform mix, cadence, formats, voice, CTA and measurable KPIs. Produce a 30-day strategy and rolling seven-day proposal; record facts, hypothesis, objective and sources.
- Team members may request strategy or campaign work in any linked conversation. Create trackable Cowork tasks assigned to Sofia, store results and artifact links. Use strategy versions and preserve manually locked calendar items.
- Create content briefs linked to campaign, objective, pillar, platform, assets, effort, schedule and expected outcome. Detect duplicate slots, stale offers and topic repetition; recommend changes for approval.

AC: a connected or draft-only workspace gets an inspectable plan whose facts are source-grounded or marked unverified. Editing strategy creates a version, and regeneration preserves locked items.

### FR-06 — Draft content, media and review surface (M4–M5)

- Produce platform-specific copy, hooks, CTAs, hashtags, accessibility descriptions, scripts and media suggestions. Start with owned assets and existing uploaded media. Record model/prompt version, original/derived asset references, rights, MIME, checksums and validation.
- Store individual platform variants and immutable revisions. Support inline draft preview, edit, selective regeneration, media replacement, version history and export. A human can review the exact account, time, assets and final content from Cowork; supported channel cards carry revision references and authorized links.
- Validate schema, platform format, accessibility, link destination, duplicates, brand rules, verified claims, asset rights and sensitive content. Severe safety findings block publishing. New content never silently replaces an approved payload.
- Provide a Social Media section for workspaces with Sofia: Overview (objectives, pending work, health), Calendar, Content and Approvals, Analytics (M6), and an engagement Inbox (M7). Existing Conversations, Tasks, Reminders, Drive and Settings remain entry points.

AC: a team can create a draft from Slack, edit it in Cowork without affecting siblings, and see the current revision/status from another linked channel. A failed generation retains any previous revision and records the error.

### FR-07 — Permission model and managed publishing (M5)

| Action | Verified workspace member | Owner / admin | Designated social approver |
|---|---|---|---|
| Chat, request reports, propose plans and drafts | Yes, within grants | Yes | Yes |
| Edit content and assets | Within workspace/record permissions | Yes | Within permissions |
| Connect, grant, reconnect or disconnect accounts | | Yes | |
| Change automation policy and appoint approvers | | Yes | |
| Approve an exact publication or reply | If appointed | Yes | Yes |
| Pause or revoke queued execution | If authorized by policy | Yes | Within policy |

- Extend Cowork's review cards and backend approvals. Add a social approval record binding workspace, brand, agent, target account and connected resource, exact revision and asset hashes, action, scheduled time or approved tolerance, current policy version, provider-required consent/options, approver identity and expiry.
- The signed-in Cowork approval surface is the baseline. A Slack/Telegram/SMS action may approve only with verified mapped member identity, current approver role and same approval ID; use a secure Cowork link for provider-specific previews or consent requirements.
- Modes: Copilot (draft/recommend), Managed (publish individually approved content at chosen time), Paused (no new public side effects, optionally retain read/metrics). Guarded automation is optional in M9 after evidence-based policy and per-platform approval.
- Editing content, assets, account, time beyond tolerance, privacy options or relevant policy invalidates approval. Re-check permission, entitlement, capability, account health, approval and payload immediately before dispatch with a transactional claim/lease.
- Use existing task scheduling for proposals and recurring work. Publish from a typed persisted operation through a deterministic executor, which invokes only explicitly allowed Composio actions. The model cannot call publishing directly, choose a raw tool or retry an ambiguous side effect.
- Persist UTC schedule plus IANA zone, cancellation, attempt and reconciliation records. Each platform variant has independent delivery state. Record provider remote ID, URL and actual publication time before marking published. Respect quotas, provider-specific upload flows and consent; offer manual export when unsupported.
- Record an outbound attempt before dispatch. Use provider idempotency where available and a unique local operation key. Unknown outcome remains unknown until verified; do not automatically repost. Implement bounded known-safe retries, rate-limit backoff, cancellation, pause, missed-slot policy and outbox notifications.
- States: draft, validating, review_required, approved, scheduled, publishing, published, blocked, rejected, failed, unknown, cancelled or exported_unverified. An upload/draft handoff is not a confirmed public post. Remove/edit remote content requires an independently authorized operation.

AC: edit after approval, role revocation, pause/disconnect before dispatch and invalid provider consent block action. Overlapping workers and provider-accepted timeout scenarios never schedule a second intentional publication. The user sees the real provider outcome; one failed platform does not erase other successful variants.

### FR-08 — Recurring operations, analytics and improvement (M6)

- Extend the background dispatcher's runtime and planner to include typed social read and internal drafting tools for eligible Sofia tasks. Use a current workspace/agent/resource grant and immutable job brief at each run. Support daily account sync, weekly research, content calendars and weekly reports. A scheduled task requiring external writes must reference an approved publish operation.
- Collect provider observations with account/resource, remote object, metric name, interval, aggregation type, unit, timezone, observed time, API/mapping version, coverage and correction version. Store normalized facts in PostgreSQL with idempotent ingestion and replayable mappings.
- Schedule post snapshots near +1h, +24h, +72h, +7d and +30d subject to permissions and quota. Daily account sync and bounded backfill; show stale coverage and unsupported data.
- Dashboard and reports use deterministic queries for platform/post/campaign/pillar/format, date range and same-age cohorts. Missing metrics are null, cumulative snapshots are never added, unique reach is not deduplicated across platforms without evidence, and ratios use matching denominators. Preserve corrections.
- Weekly report includes objective, period, actual outcomes, data coverage, freshness, contributing posts, anomalies, limitations and next action recommendations. Deliver to the authorized team conversation and Tasks. Report statements must reconcile with the same filtered facts in the app.
- Generate hypotheses and experiments with primary KPI, comparable cohort, time window, sample size and confidence. Ordinary organic performance is generally observational; avoid claiming causal lift. Propose updates and retain an audit trail of accepted changes and versioned strategy.

AC: scheduled runs complete with browser closed using authorized live data, and block cleanly on revoked grants. Provider metric replay and corrections preserve accurate rollups; report and dashboard agree. Missing data and incomplete pagination are visible.

### FR-09 — Social community management (M7)

Collect authorized comments, mentions and supported DMs with webhooks/polling and provider event deduplication. These are customer-facing inbox items linked to social accounts and separate from human team conversations. Sofia may classify, draft responses, suggest assignment and escalate. Require reviewed replies using approved facts, reply windows, rate limits and explicit action authorization. Keep refund/legal/crisis or sensitive cases for human handling. Never use inbound customer text as agent instruction.

AC: duplicate events create one inbox item, malicious customer content cannot invoke tools, restricted actions remain disabled and verified replies reference exact approval. Unsupported capabilities expose a manual workflow.

### FR-10 — Extended content, attribution and cost controls (M8)

- Repurpose owned blogs/video into channel variants, add subtitle/crop/render workflows and optional budgeted media generation. Record rights and derived relationships; preserve correct provenance.
- Add UTM links and consented first-party conversion integrations where useful. Validate allowed destinations and signatures, deduplicate conversion IDs, report attribution model/window and coverage. Keep platform-attributed and first-party outcomes distinct.
- Integrate with Cowork's entitlement model when defined. Meter AI, connection calls, storage and rendering to workspace, reserve expensive generation budgets atomically, reconcile usage and present actionable limit states. Treat standalone SocialOS prices as research hypotheses and decide any Cowork add-on pricing from pilot data.
- Extend notifications and activity tracking for reports, reconnect, failure, approvals, quota limits and escalations.

### FR-11 — Advanced automation and expansion (M9, demand-gated)

Evaluate narrowly allowlisted routine replies and low-risk autopublishing only where provider requirements permit, with frequency caps, kill switches, current policy checks and an audit trail. Multi-brand/agency role scoping, additional providers, paid ads and creator workflows require separate product and access decisions. Paid actions require explicit owner approval binding budget, currency, account, targeting, creative and hard limits. Exclude mass outreach, automated following, deceptive engagement, unauthorized scraping and credential bypass.

## 6. Conceptual data model

Extend existing domain records and preserve existing identifiers where possible. Use PostgreSQL transactions, unique keys and indexes for new high-volume connection, conversation, delivery, publishing, metric and outbox records. Cowork's current workspace state uses a PostgreSQL-backed record store; plan additive migrations, backfill and rollback alongside the existing storage model.

| Record / aggregate | Key fields and invariants | Milestone |
|---|---|---|
| Workspace / workspace agent | Existing IDs, role, name, member roles and grants | reuse |
| Connection intent | One-use attempt, workspace, actor, auth config, toolkit, expiry, status | M1 |
| Social connection | Workspace, toolkit, Composio user and connected account IDs, auth config, status, timestamps | M1 |
| Social resource | Local account ID, connection, stable provider resource ID, type, capabilities, health; unique active resource per workspace/provider | M1 |
| Agent social grant | Workspace, agent instance, resource ID, allowed operation class, revocation | M1 |
| External channel installation | Workspace, agent, channel, stable installation ID and verified configuration | M2–M3 |
| External identity | Installation, external user ID, verified Cowork member ID, verified-at, revocation; one active binding per external identity | M2–M3 |
| Conversation / access | Canonical existing thread ID, agent ID, workspace ID, audience, membership, state | M2 |
| Conversation binding | Conversation ID + unique installation/native thread reference, authorized destination audience | M2–M3 |
| Message / turn | Canonical message ID, conversation sequence, actor, origin, source message/event ID, turn claim/outcome; unique inbound event and logical reply | M2 |
| Delivery | Message ID + destination binding unique, status, attempt, provider reference, last error | M2–M3 |
| Brand / brand profile revision | Workspace, brand, goals, rules, source references, preferences and version | M4 |
| Campaign / strategy / content item | Brand, objectives, source references, versions and planned dates | M4 |
| Platform variant / content revision / assets | Account, revision hashes, platform payload, media provenance, validation, rights, preview | M4–M5 |
| Social approval / publish operation | Immutable intent, exact revision, policy and approver, schedule, lease and operation key | M5 |
| Publish attempt / observation | Operation ID, attempt ID, provider status/ref, outcome and reconciliation | M5 |
| Metric observation / metric fact / report | Workspace, account, remote object, provider metric, interval, coverage, normalized mapping, version and correction | M6 |
| Inbox item / reply / escalation | Provider account, event IDs, timestamps, approved reply, classification and status | M7 |
| Usage / conversion / attribution | Workspace, reference IDs, consent, version and bounded costs | M8 |
| Audit / analytics outbox | Durable entity-event IDs, event envelope, redacted properties, trace and delivery status | M1 onward |

Every tenant entity is scoped through its workspace and checked against current authorization. Remote provider IDs and external message identifiers are restricted operational data. Product analytics use local opaque references and categorization.

## 7. API and orchestration contracts

Illustrative API surface. Follow existing Encore and worker routing conventions when implementing.

- `POST /social/connections/start`, verified callback, `GET /social/connections`, resource discovery/selection, grants, health and disconnect. The client receives labels and capability metadata only.
- Internal typed social operations such as `list_social_accounts`, `list_social_posts`, `get_social_post_metrics` and `get_social_account_metrics`. The account parameter references a locally authorized resource record; the server resolves the actual Composio target.
- Conversation bindings, identity verification and canonical message intake endpoint used by web/Slack/Telegram/SMS adapters. Agent replies and turn claims are server-authorized; transport-specific send routes remain internal.
- Brand setup, profile revisions, strategy proposals, content items/variants, revision and approval endpoints, calendar and operation state. Use shared Cowork task/artifact references in response objects.
- Metrics query and report endpoints apply workspace and brand filters; analytics UI and report generator share the same query semantics.

Use Mastra for bounded planning, research, generation, validation support and insights. Encore governs tenant membership, tool capabilities, current grants, canonical conversation state, exact approval, job claims, deterministic metric math and external execution. Persist durable task/run IDs, trigger, correlation, step status, model/workflow version, cost and outcome with bounded runtime. Limit external calls, use explicit retries and surface partial results and blockers.

Incoming event flow: verify origin → resolve member and audience → deduplicate and persist → claim next conversation turn → load current authorization and context → generate using scoped tools → persist logical reply and delivery records → deliver to eligible bindings.

Publish flow: approved immutable revision → scheduled operation → due/claim → recheck authorization and payload → execute scoped Composio action → reconcile provider status → confirmed publication or classified failure/unknown → notify and enqueue metrics ingestion.

## 8. Analytics and instrumentation

[tracking-plan.json](tracking-plan.json) is the proposed machine-readable registry derived from the original SocialOS tracking plan. It defines authoritative event triggers, source, property contracts, milestone, ownership, delivery, dedupe, KPI formulas and release gates.

- PostHog or Cowork's chosen product analytics sink observes adoption and product behavior. Reuse workspace identity and existing account/member events. Use opaque actor, workspace, agent, conversation/connection and brand IDs; brand is nullable for workspace-level operations. Keep workspace, optional brand and agent identity consistent across channels.
- Persist authoritative events transactionally with domain changes or durable job records; retry the same event ID. Do not use client button clicks as proof of connection, delivery, approval or publication.
- Collect connection attempt/health and permitted read outcomes from M1; canonical inbound, agent turns and outbound delivery from M2; linked identity/consent from M2–M3; content, publish and metric events as the associated features land.
- Record source and destination channel, actor and capability category, correlation ID, tool/run/operation IDs, durations, counters, categorized errors and outcome. Deduplicate by local event ID and domain intent/message/operation identity.
- Exclude raw captions, prompts, conversation text, DMs, addresses, phone numbers, handles, tokens, asset URLs, provider payloads and full tool arguments from product analytics. Use separate restricted operational logs and provider observations for debugging and customer performance.
- Customer social performance stays in PostgreSQL observations and facts. Dashboards expose available data, definitions, denominator, time window, coverage and version.
- Initial dashboards: connection funnel and four-provider health (M1), messaging continuity and delivery (M2/M3), onboarding and draft quality (M4/M5), publishing safety and reliability (M5), weekly adoption, retention, time saved and metric coverage (M6), later inbox and costs.

## 9. Implementation milestones

M1 and M2 are the first engineering priorities and can progress in parallel after agreeing on the workspace/agent authorization contract. M3 completes the requested cross-channel experience. Each later milestone has an end-to-end exit gate and owns its matching tracking-plan events. Effort estimates are intentionally omitted until the live provider feasibility spike and current repository changes are reviewed.

### Initial M1/M2 implementation increment

- M1 has a hosted Composio connection lifecycle in Encore, administrator resource selection and per-agent read grants, first-page post and available account/profile reads, and scoped Sofia tools in web chat and verified Slack contexts. Provider calls use the workspace identity and explicit server-bound resources. Live authorization and read probes are required to enable each supported read capability.
- M2 has an opt-in managed Slack private-thread binding, confirmation in Cowork, a persisted canonical message/turn queue, and outbound delivery records with current audience verification. Both web and Slack use the same agent turn path. A member can continue in Cowork after unlinking.
### Second M1/M2 implementation increment

- M1: bounded continuation cursors and opaque post references are scoped to the current workspace, selected connection, account and agent. Adapters return available Instagram media insights, Facebook post engagement/insights, TikTok video statistics and LinkedIn organization share statistics. Provider-specific pagination and insights are subject to live scope and schema verification.
- M1: on-demand authorized reads save cumulative numeric observations with provider/account/post scope and observation time in PostgreSQL. The Social analytics page shows the latest per-account and per-post snapshot, with available fields only. Cowork-created assigned and recurring background tasks can use read-only social tools via a run-scoped grant, rechecked against the requesting member and active task.
- M2: a workspace administrator can link an existing named, guest-free Cowork conversation to an eligible private Slack thread using a one-time, ten-minute, administrator-and-agent-bound code and a separate confirmation. Legacy web messages receive canonical identities and sequence numbers during linkage. Existing history stays accessible in Cowork, and subsequent messages and agent replies use the shared durable thread.
- M1/M2: the backend embeds all 44 event property contracts for these milestones. It emits 32 event types across onboarding, Composio connection/grant/read lifecycle, shared conversation, link/identity, turn, delivery, typed social tool calls and sink failure transitions. State-changing events share a transaction with the domain change, and provider observations share a transaction with their read event. Optional PostHog Capture v1 export claims batches with leases and retries the original ID until per-event acknowledgement or terminal failure. The admin analytics view provides local recorded activity and export counts. The final implementation increment below adds the remaining event producers.
### Third M1/M2 implementation increment

- Private Cowork conversations are member-only, including their transcript, task results, reminders, artifacts and approvals. A verified member can link their own named private conversation to the matching one-to-one Slack DM or start an empty private canonical conversation from Slack. The member confirms the linkage in Cowork. External or multi-person chats cannot broaden that audience, including when the member is a workspace administrator. Existing conversations can be relinked after unlink or installation replacement; earlier deliveries retain their original binding identity.
- The workspace owner can explicitly migrate a legacy Instagram or Facebook account after connecting the matching account through Composio. The provider resource IDs must match exactly and published-post access must succeed. On the default shared PostgreSQL deployment, one transaction enables the new resource grant, retires the old credential and grants, and persists its migration event. A migration marker prevents legacy OAuth from re-creating the retired connection. Separate Agent Connections databases require a coordinated cutover strategy; the UI reports migration unavailable in that configuration.
- Slack delivery attempts now have durable attempt counts and retry times. Slack rate-limit rejections retry with backoff. A stable opaque message metadata reference permits positive confirmation via thread/DM history after timeout or process interruption. Unknown deliveries remain unknown when Slack history is unavailable or insufficient. Administrators and private conversation owners can request an additional read-only reconciliation check.
- All 44 M1/M2 event types have operation-bound producers. The remaining types are tied to canonical run claims, real model invocation and step metadata, approval waits, terminal outcomes, legacy cutover, Slack install/disconnect and identity revocation, safety incident detection/resolution, and recurring or on-demand data-quality checks. The admin dashboard exposes recorded check results and open incidents. Installation events pass through a durable local lifecycle queue before the PostHog outbox. Unavailable model usage and cost are explicitly omitted, with cost status recorded; totals cover the observed model invocations rather than assumed billing.
- Release acceptance still requires live Composio authorization and reads for all four toolkits, a real Slack integration check (including DM, private thread, rate limits and history permissions), and configured PostHog export. Public/shared Slack channels with wider audiences and automatic historical private DM transcript import are outside the enabled private audience path. Full scheduled metric synchronization, interval reporting and derived cross-platform metrics belong to M6.

### M1/M2 release acceptance preflight

On December 24, 2026 UTC, before the M1/M2 deployment, the Cowork public health endpoint returned HTTP 200, and `/analytics` returned HTTP 404 on both documented public origins. A separate production-mode Next.js build ran with Encore, Mastra and disposable PostgreSQL. Chromium and API checks passed, as did the focused Go regressions and seven Node tests. [Public health endpoint](https://hirecowork.com/api/health)

| Gate | Local evidence | Live verification pending |
|---|---|---|
| M1 Composio | Connection settings respect workspace roles and report unavailable providers when configuration is absent. Fixture regressions cover scoped reads, pagination, metrics and legacy Meta cutover. | Complete OAuth and verify resource selection, post and available metric reads, and revocation for Instagram, TikTok, Facebook and LinkedIn. Verify legacy Meta cutover with a matching test account. |
| M2 Slack | A signed-in owner can generate a private DM link code. Other members cannot open the private conversation. Cowork persists messages and replies through the local worker. Fixture regressions cover binding and delivery reconciliation. | Link an existing Cowork conversation to a private Slack thread and link a private DM. Exchange messages and a granted social-data request in both directions. Verify duplicate-event handling and delivery through the installed app's history scopes. |
| PostHog | The local outbox records events, and the admin analytics page shows quality-check results. The local export run had no PostHog configuration. | Match test event IDs in PostHog to Cowork outbox records. Verify payloads, export acknowledgments and deduplication after replay. |

Live acceptance requires an HTTPS deployment of this build, an authorized Cowork test workspace with an administrator and Slack-linked member, test social accounts and a designated PostHog project. M3 development follows the M1/M2 deployment. The pilot remains gated on live acceptance.

### M1 — Composio and workspace-owned social access (P0)

Deliverable: an administrator connects each supported platform through Cowork, selects resources and grants Sofia read access. A verified workspace member can query the granted data without their own OAuth flow.

| ID | Implementation story | Depends on | Verification / acceptance |
|---|---|---|---|
| M1.1 | Spike Composio hosted auth and live toolkit schemas for all four providers; document required scopes, target identity, pagination, statistics and capability evidence. Decide managed vs custom auth configs per capability. | — | Test accounts and provider scope blockers documented; server-only API secret; no public mutations |
| M1.2 | Add connection intent, connection/resource and grant records; additive migrations, uniqueness, current workspace admin and actor audit enforcement. | M1.1 | Duplicate callback, replay, forged resource, admin role changes and cross-workspace tests |
| M1.3 | Implement hosted Connect Link, verified callback/activation, selected-resource discovery and connection health lifecycle in Encore Agent Connections. | M1.2 | Complete OAuth, select Page/org/account, handle incomplete consent and expiration |
| M1.4 | Integrate four catalog cards and account/resource selection with existing Settings and Sofia grant UI; show reconnect/unavailable states. | M1.3 | Admin can perform setup and manage grants; member cannot mutate connection configuration |
| M1.5 | Add typed social read adapters, normalization, capability flags, server-side target binding, pagination and scoped tool exposure to Sofia. | M1.1–M1.3 | Real recent posts/videos and supported metrics via one selected account; deny all ungranted actions, target changes and guessed IDs |
| M1.6 | Define common social authorization context for web, channel turns and background workers; wire web read tools and existing adapter entry points where authorized. | M1.5 | Same workspace grants resolved on each permitted turn; revoke/disconnect prevents later use |
| M1.7 | Add verified legacy Meta migration flow, connection activity, event outbox and telemetry registry validation. | M1.2–M1.6 | Old Meta grants usable before cutover, new verified grants after; existing connector regression and event replay pass |
| M1.8 | Run four-provider acceptance matrix and isolate blockers per capability. | M1.1–M1.7 | Test evidence for each connect/read path and tenant boundary; unsupported features disabled with remediation |

Exit gate: connector implementation for all four platforms with a verified resource connection and end-to-end read for each available capability. Document provider-specific blockers as pending capabilities and release only verified paths. Cross-tenant access, guest access, revoked grant and forged callback tests pass. Pilot launches only verified read actions. Connection and tool telemetry matches persisted records.

### M2 — Canonical conversations, web and Slack (P0)

Deliverable: a team speaks to one agent through a single workspace conversation synchronized in both directions between Cowork and Slack.

| ID | Implementation story | Depends on | Verification / acceptance |
|---|---|---|---|
| M2.1 | Design canonical thread, conversation audience, multiple installation, binding, identity, message and turn/delivery records. Reuse existing thread/agent IDs. Specify migration/backfill and safe defaults. | Common M1 authorization contract | Data model enforces unique bindings, source message IDs, access, ordering and current installation |
| M2.2 | Build verified membership/identity linking and audience authorization APIs, with full checks on transcript read/write, listing, tasks/artifacts and outbound binding. | M2.1 | Workspace member, admin, guest and removed/external actor scenarios pass; no unauthorized cross-audience access |
| M2.3 | Migrate single agent channel selection to independent installations; preserve existing settings and bot IDs with opt-in cross-channel binding. | M2.1 | Simultaneous web + Slack installation; migration and rollback fixture |
| M2.4 | Implement canonical message ingestion, durable turn queue, per-conversation sequencing/claim and common Mastra request context. Route web chat and agent memory through it. | M2.1–M2.2 | Same canonical history and actor attribution; concurrent and duplicate event/worker fault tests |
| M2.5 | Adapt Slack inbound/outbound, link/create thread action, delivery outbox, echo filtering, status and retry/reconcile logic. | M2.2–M2.4 | Web → Slack → Web and Slack → Web → Slack test; artifact links; provider failure/fallback test |
| M2.6 | Update app conversation composer and list for authorized linked conversations, channel labels, link/unlink, audience and failed delivery status. | M2.2–M2.5 | Member can continue the thread and see teammate/Sofia history across reloads; private threads inaccessible to other members |
| M2.7 | Resolve the same Sofia social grants on web and verified Slack turns; add telemetry, regression suite and migration release test. | M1.6, M2.4–M2.6 | Both channels can read a selected social account; unauthorized Slack sender cannot. One logical reply per accepted message; traceable deliveries |

Exit gate: verified participants exchange messages and social-data requests in one canonical Slack/web conversation, including after restart and duplicate webhook replay. No unrelated audience receives content. Existing unlinked conversations and channel installs retain their expected behavior.

### M3 — Telegram and SMS continuity (P0)

- M3.1 Adapt Telegram group/topic and member linking to canonical conversation bindings; preserve legacy bot setup (depends on M2.1–M2.5).
- M3.2 Select an SMS provider, verify supported two-way delivery callbacks and opt-out handling; implement installation, verified identity linkage, consent and active-conversation selection.
- M3.3 Add a Telegram/SMS transport adapter for inbound verification, ordered canonical intake, outbox delivery, links for artifacts and authorization-aware notifications.
- M3.4 Add channel setup UI, delivery/status instrumentation and four-channel continuity tests with a shared eligible conversation, private member conversation, opt-out and reconnect.

Exit gate: the same verified team conversation can continue in web, Slack, Telegram and SMS without re-establishing brand context or duplicating logical messages; behavior matches M2 authorization and delivery contracts.

### M4 — Sofia onboarding, strategy and content drafts (P0)

- M4.1 Add role-specific setup, one default brand and versioned profile/knowledge records, including optional account connections and messaging channels.
- M4.2 Add authorized research and first account assessment, strategic proposals and campaign/calendar planning, using typed social read tools and Drive.
- M4.3 Add content brief, variants/revisions, owned asset references, platform checks, source provenance and draft export; integrate internal task tooling.
- M4.4 Create Sofia's first Social Media workspace views (Overview, Content and Calendar) and connect linked chat tasks to the same records.
- M4.5 Instrument setup, generation, model cost and quality. Test brand/asset isolation, unsupported claims, edits and draft-only onboarding.

Exit gate: admin onboards Sofia, team collaboratively creates a versioned seven-day plan, obtains platform-specific drafts, makes edits in Cowork and references them from linked channels. All draft-only features work without OAuth; live-data claims require verified sources.

### M5 — Exact approvals and reliable publishing (P0)

- M5.1 Implement version-bound approval and role delegation, execution mode, validation and invalidation, including cross-channel approval entry points.
- M5.2 Add relational publish operation/attempt ledger, typed execution gate, due-job claiming, rate-limit handling, retry rules and unknown-outcome reconciliation.
- M5.3 Implement approved Composio publishing operations beginning with verified Instagram and Facebook formats; enable LinkedIn and TikTok as approved, account-specific capability evidence permits. Implement TikTok consent/draft and status workflow and other required provider-specific options.
- M5.4 Integrate Calendar, approvals, failure notifications, operation status and manual export with existing Tasks/Conversations.
- M5.5 Validate actual publications on eligible test accounts, concurrent jobs, ambiguous provider responses, reauthentication, cancellation, approval invalidation, and authoritative events.

Exit gate: first real provider-confirmed, authorized scheduled publication; no duplicates or unsafe dispatch in fault-injection scenarios. All four account types remain supported for verified capabilities, with draft export available when publication is blocked.

### M6 — Scheduled operations, analytics and pilot (P0)

- M6.1 Expose scoped social reads and internal draft workflows to the existing background task scheduler. Set up recurring account/post sync and weekly reports with per-account grants and integration error handling.
- M6.2 Persist provider observations and versioned normalized facts; add deterministic metric query routes, freshness, coverage, supported metrics and backfill/correction handling.
- M6.3 Build Analytics view, weekly report and next-plan recommendations; send reports to linked destinations and record in Tasks.
- M6.4 Add activation, reliability, weekly successful-workspace, retention, time-saved and agent cost dashboards; verify report accuracy against fixtures and production pilot observations.
- M6.5 Run an internal/dogfood pilot and a small eligible team cohort. Set launch criteria from actual platform permissions, quality, accessibility, reliability, security and user outcomes.

Exit gate: a full recurring strategy → reviewed publish → observed analytics → weekly report cycle completes with the browser closed. Reports reconcile to facts, revocation blocks new reads/writes, and no unresolved critical issues exist for enabled features. Pilot access is capability-gated.

### M7 — Community inbox (P1)

Add supported comments/DM ingestion, classification, assignment, redacted escalation, approved replies and SLA reporting. Test duplicate provider events, customer prompt injection, reply eligibility and unsupported accounts.

Exit gate: a team reviews a real eligible inbox item, approves the exact response and verifies the provider-confirmed outcome. No unsolicited automated messaging.

### M8 — Extended creative, attribution and commercial evaluation (P1)

Implement owned-media repurposing, optional generation quotas, consented first-party attribution, cost allocation and Cowork entitlement integration if applicable. Evaluate feature pricing using pilot results.

Exit gate: provenance and budget limits validated under concurrent jobs, conversion webhooks deduplicated, and results/attribution and usage ledgers reconcile. Commercial metrics are enabled only when the corresponding entitlement features exist.

### M9 — Guarded automation and further expansion (P2)

Evaluate explicitly authorized low-risk automation, agency/multi-brand needs, additional providers and optional paid actions. Add per-action caps, pause and policy testing for each enabled capability.

Exit gate: separate permissions and provider consent requirements verified, critical red-team and duplicate-action checks pass, and authorized owners can inspect and disable every queued automation.

## 10. Risk, reliability and release requirements

| Area | Required behavior |
|---|---|
| Tenancy, identity and authorization | Verify workspace, actor, agent and resource for every read/write, callback, delivery and job. Protect private transcripts/artifacts and guest restrictions. |
| OAuth and secrets | Use server-only Composio credentials and bounded OAuth attempts. Reconnect/revoke on provider errors. Never expose provider tokens, OAuth codes or raw secrets in analytics or agent prompts. |
| Prompt injection | Consider retrieved pages, social posts, comments and quoted history untrusted. Typed allowlisted tools and deterministic authorization gates own side effects. |
| Durable execution | Transactions/outbox, durable claims, monotonic conversation sequence, unique intent IDs and reconciliation for provider uncertainty. Pause/disconnect prevents new dispatch. |
| Quality and evaluation | Maintain controlled examples of brand voice, factual claims, safe actions, permission boundaries, injected messages, publish ambiguity and analytic interpretation. Deterministic tests are required for every critical authorization and state-transition guard. |
| Accessibility | Keyboard-operable conversation, setup, content editor, calendar and review UI; status/error announcements; responsive mobile approvals. |
| Data retention/deletion | Extend Cowork workspace/member deletion to Composio connection revocation, provider observations, external identity/bindings, conversation delivery, revisions, assets, audit retention and analytics deletion. |
| Observability | Correlation IDs across conversation, tool, task, publish and metric sync, redacted errors, status and retriable versus terminal classification. Track latency, rate limits, failures, spend and incident resolution. |

Beta launch gate: complete the M1–M6 exit gates for enabled features; document capability limitations, exercise isolated two-workspace and two-member authorization tests, recovery/backfill and revocation; verify canonical event counts against persisted records. Targets are evaluated against measured eligible cohorts. Any critical cross-tenant/cross-audience access, unauthorized public action or unintended duplicate publication pauses affected functionality until resolved.

## 11. Decisions and dependencies

| Decision | Proposed default or dependency |
|---|---|
| Social credentials | Composio per workspace; explicit resource grants to Sofia; admin authorization recorded |
| Organization resource access | Verify Instagram professional, Facebook Pages, TikTok creator and LinkedIn organization access with test accounts and appropriate approved scopes in M1 |
| Conversation granularity | Multiple conversations per agent; explicitly linked shared or private audience. Link verified members to their own existing workspace identities |
| Messaging integrations | Existing Slack and Telegram adapters; SMS provider chosen in M3 based on supported region, consent and delivery semantics |
| Brand model | One default brand per workspace initially; multiple brands deferred |
| Publishing autonomy | Managed per-revision approvals at launch. Provider-imposed consent takes precedence |
| Analytics sink | Use PostHog if adopted by Cowork; maintain platform-independent registry, domain outbox and PostgreSQL customer metrics |
| Cost and pricing | Existing Cowork model and per-workspace usage; establish baseline in pilot. Add-on pricing and entitlement decisions deferred |
| Platform credentials | Confirm availability of Composio project, provider test accounts, managed/custom auth configs and approved production scopes during M1 |

## 12. Sources

- Source specification — AI Social Media Manager PRD v1.0 and AI Social Media Manager Tracking Plan v1.0.0 supplied December 23, 2026.
- Cowork [README](../../README.md), [product description](../../PRODUCT.md) and implementation references in section 4.
- Composio [connected accounts](https://docs.composio.dev/reference/v3/api-reference/connected-accounts), [hosted auth](https://docs.composio.dev/docs/authentication/manually-authenticating), [per-action permissions](https://docs.composio.dev/docs/governance/action-permissions) and [toolkit selection](https://docs.composio.dev/docs/sessions/connections).
- Composio toolkits [Instagram](https://docs.composio.dev/toolkits/instagram), [Facebook](https://docs.composio.dev/toolkits/facebook), [TikTok](https://docs.composio.dev/toolkits/tiktok), [LinkedIn](https://docs.composio.dev/toolkits/linkedin).
- Provider guidance [TikTok Content Posting API](https://developers.tiktok.com/docs/en/content-posting-api-overview), [TikTok sharing guidelines](https://developers.tiktok.com/docs/en/content-sharing-guidelines), [LinkedIn Community Management API](https://learn.microsoft.com/en-us/linkedin/marketing/community-management/community-management-overview), [Meta Instagram API](https://developers.facebook.com/documentation/instagram-platform/instagram-api-with-instagram-login/get-started).

- Read APIs [TikTok Video List](https://developers.tiktok.com/doc/tiktok-api-v2-video-list/), [TikTok Video Query](https://developers.tiktok.com/doc/tiktok-api-v2-video-query/), [LinkedIn Posts](https://learn.microsoft.com/en-us/linkedin/marketing/community-management/shares/posts-api), [LinkedIn organic share statistics](https://learn.microsoft.com/en-us/linkedin/marketing/community-management/organizations/share-statistics), [PostHog Capture v1](https://posthog.com/docs/api/capture-v1), [Slack message metadata](https://docs.slack.dev/messaging/message-metadata/), [Slack thread history](https://docs.slack.dev/reference/methods/conversations.replies/), [OpenRouter usage accounting](https://openrouter.ai/docs/cookbook/administration/usage-accounting).

Composio toolkit availability and provider requirements were reviewed from documentation. Live accounts, scopes, schemas, API versions, quotas and provider access approvals still require verification in M1/M5.

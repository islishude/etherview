# Design Style Guide

Etherview's interface must remain simple, modern, information-first, and consistent
across the application. This guide defines the visual and interaction rules for
new pages and subsequent style changes, based on the current explorer design.
It is required reading before changing UI presentation or shared components.

The [stylesheet guide](../web/src/styles/README.md) owns CSS module responsibilities
and cascade order. The [development guide](development.md) owns change workflow.
The [testing guide](testing.md) and [Makefile](../Makefile) own verification commands
and their scope. The [browser architecture](architecture/web.md)
governs accessibility, asset loading, and browser security.

## Design principles

Start with the question that brought someone to the page. The first screen
should identify the subject, show the facts needed to answer that question
and make the next useful action easy to find. Give a field more prominence
when it changes how someone interprets the result or what they can do next.

Use the same visual language across routes, themes and languages. Typography,
alignment and spacing establish hierarchy. Use a border to group related
content, a color to convey meaning and an icon to help identify an action.
Avoid nested cards, repeated headings, decorative gradients and heavy shadows.

## Information hierarchy

| User question                            | Show first                                                                      | Keep within reach                                                                   |
| ---------------------------------------- | ------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------- |
| What is happening on the network?        | Search, recent activity, latest blocks and transactions                         | Indexing progress below the lists and links to the full history                     |
| What happened to this transaction?       | Action, outcome, value, fee and any failure reason                              | Participants and block in labelled rows, logs and execution traces in separate tabs |
| Did this UserOperation succeed?          | Its own outcome, sender, actual gas cost and link to the bundle                 | Request parameters, calldata and events                                             |
| Where does this ENS name point?          | Resolved address and expiration                                                 | Ownership and the observations behind the displayed data                            |
| Which account am I using?                | Signed-in address, copy action and links to transactions, assets and CSV export | Watchlist, API keys, billing and administration in their own sections               |
| How can I refine an unsuccessful search? | Original query, result state and supported inputs                               | The header search field for correcting the query                                    |

Use aligned rows or a table when people compare the same field across records.
Use a disclosure for supporting evidence about one record. Use a tab when
people can pursue a separate task, such as tracing execution. Keep the result
and any recovery action visible while the supporting detail is collapsed.
When a summary leads to another view, link to that specific record or section.
For example, the bundle link opens the transaction's User Operations tab.

Keep related tasks independent. A reader can copy a blob's versioned hash
from its metadata even when the body is unavailable. A user who follows a
saved verification link can still sign in to read the result when new
submissions are closed. Omit the return action when there is no form to edit.

## Color, typography, and layout

The explorer uses neutral surfaces with a blue brand accent in both themes.
[`foundation.css`](../web/src/styles/foundation.css) owns the shared color,
typography, radius and shadow tokens. Brand colors identify interactive elements.
Use `--success`, `--warning` and `--danger` to communicate outcomes. Use the system
sans-serif stack for UI and monospace for hashes, addresses and source. Numeric
values use tabular figures. Panels use 8–12px corners and fine borders. Reserve
`--shadow` for popovers and dialogs.

The homepage gives the global search form its own space above recent activity.
Other routes keep the same search in the header. A visualization of the latest
block hash links to the exact block. Recent activity uses one home snapshot,
weights gas by total capacity, and labels the latest block's base fee separately.
Keep indexing details below the activity lists.

The shared shell has a 1280px maximum content width. Below 1024px, explorer
navigation becomes an expandable link list. Below 768px, search occupies its
own row and summary grids stack. Wide data tables scroll within their own
focusable container. Language, theme, wallet and account controls
remain reachable without expanding explorer navigation.

`NavigationDisclosure` contains ordinary links with native Tab order.
Escape returns focus to its trigger, and outside pointer/focus and
link activation close it. Keep wallet connection and SIWE account identity
separate, preserve capability-gated links, and never add initial imports of
route-only dependencies for shell decoration.

Keep spacing compact but readable. Reuse the spacing and alignment of neighboring
shared components, with clear separation between sections and related controls.
Avoid oversized empty areas or tighter layouts that impair scanning or interaction.
Preserve existing responsive breakpoints and their feature-specific meanings as
documented in the stylesheet guide.

Group each label with its control using `field-control`. In account forms,
leave about 6px between the label and its input and 16px between field groups.
Use the parent grid's gap for spacing and remove default heading and paragraph
margins inside it. Keep checkbox labels next to their controls when rows wrap.

Center the wallet menu title across the full popover. Keep the wallet's chain ID
beside its address so connecting a wallet leaves the title in place. Align the
provider icons and names in columns when several wallets are available.

Long addresses and hashes may be shortened visually only when the complete value
remains accessible through the existing detail, disclosure, or copy interaction.
Wrap full identifiers within their container, including indented trace frames.
Never replace the underlying value with a truncated string. Keep exact numeric
values available and distinguish unavailable data from an authoritative empty or
zero result. Loading, empty, error, and retry states belong with the affected data.

## Shared components

Use the repository-owned shadcn/ui primitives in `web/src/components/ui` for
buttons, fields, cards, badges, notices, tables, pagination and tabs.
`DesignPrimitives` retains the application frame and a semantic section adapter
for Card. Import components directly from their owning module; no global barrel.
Use Button variants (`default`, `outline`, `secondary`, `ghost`, `link`,
`destructive`) and sizes instead of adding another action style. Links use
`asChild` so hrefs and modified-click navigation remain native. Table containers
remain focusable and owned by the calling view.

shadcn semantic colors in `styles/ui-theme.css` map to the foundation tokens.
The existing `--muted` foreground and radius lengths must not be overwritten
with shadcn defaults. Shared styles use the components cascade layer so explicit
component utilities win; route-specific rules retain their own lazy imports.
No Tailwind Preflight reset or external runtime styling is introduced. Keep
caller-owned selection and feedback states in explicit utility variants when
shared utilities otherwise override their legacy cascade layer.

Native checkbox/radio and select adapters preserve browser form behavior;
Radix owns local tab selection and keyboard navigation. Route tabs retain links
and router-controlled state with the same shared underline treatment. Navigation
disclosures, searchable business selectors, native dialogs and Message retain
their established lifecycle, focus and CSP boundaries.
Do not introduce an alternative treatment for the same kind of action.

Shared page titles use `components/PageHeading`. Domain pages retain
their own identifiers and summary content. Manual refresh occupies the heading
action slot and loads its styles from `api/browsingRefresh.css`. Keep stale
status compact, preserve its accessible description on mobile, and expose the
hint on keyboard focus with Escape dismissal.

The account, contract and transaction
tab primitives share the underline treatment in `components/ui/tabs.tsx`. At
desktop widths the account section links form a vertical rail with a leading
line for the current section. On narrow screens, the same links form a
horizontal strip. Keep the labels and drop the decorative icons first.
Keep secondary views horizontal and retain link destinations at every width.
Reveal the selected tab by scrolling only the tab strip. Preserve page
position and keyboard focus, and keep the active label fully visible.

Use the summary area of `DetailList` for the few values that identify an
outcome or help users decide where to go next. Keep the remaining fields in
labelled rows. Give long identifiers one clear copy action in the heading or
beside the value. Use `numeric` for right-aligned quantities without rounding
source strings. Link a metric directly to its detail when possible.

## Icons and selectors

Use a familiar symbol for the same action wherever it appears. Give actions
such as exporting CSV or publishing source a visible verb. Reserve icon-only
controls for familiar actions such as copying a hash or refreshing a view.
Leave a heading or data row unadorned when its text already identifies it.

All application UI icons use Lucide through `UIIcon`, with a 2px stroke and
14px inline/status, 16px control, 20px activity, or 24px illustration sizes.
Import the chosen Lucide icons in their owning module to retain route splitting;
do not add a global icon registry. `UIIcon` hides decorative SVGs from assistive
technology; buttons and links own translated names, titles and state. Icon-only
controls retain visible keyboard focus, and state changes must also update text
or accessible names. Containers own spacing and color, never SVG size overrides.
Dropdown indicators use `DropdownChevron` with a 14px Lucide chevron and a 1.5px
stroke. Form indicators sit 12px from the right edge with 36px text clearance.
Custom dropdowns rotate from their actual expanded state over 180ms, respecting
reduced motion; native selects keep a downward indicator.
`SelectControl` retains a native select and adds the shared decorative chevron;
forced-colors mode restores the browser arrow. Loading and disclosure icons
respect reduced motion. Brand assets, wallet/provider imagery, QR payloads and
data visualizations are content rather than UI icons and keep their own rendering.
`SourceEditorIcons` adapts the pinned CodeMirror search and go-to-line close
buttons to the same Lucide SVGs while retaining the editor's native commands
and focus handling. Editor upgrades must retain the bilingual keyboard regression.

## Feedback and accessibility

Explain a limitation once, next to the data or action it affects. Name its
effect on the reader's task. A general sync warning gives no indication of
which results are usable. Keep indexing progress in the home summary and the
administrator status view. Reserve warnings for failures and actions that
need attention.

| What the reader sees                                       | Presentation                                                                                  |
| ---------------------------------------------------------- | --------------------------------------------------------------------------------------------- |
| A complete query with no matches                           | State that there are no matches. Keep the query or filters visible.                           |
| Partial coverage with matches                              | Keep the rows visible with one compact “Partial results” badge.                               |
| Partial coverage without matches                           | Use the empty state to say “No matches in the available data.”                                |
| Data pending or unavailable                                | Explain the affected section's state locally. Never infer a zero balance or an empty history. |
| A browsing snapshot has changed                            | Keep the current results in place and indicate the change beside Refresh.                     |
| A failed operation, expired cursor or chain reorganization | Keep the consequence and any recovery action visible.                                         |

Use `BrowsingScope` and `BrowsingEmpty` for list coverage, `QueryNotice` for
request state and `CapabilityPanel` for a disabled feature. When one of these
already explains the state, omit the duplicate banner or transient message.

`components/Message` owns transient operation feedback. Messages stack at the
viewport top, use semantic theme colors and Lucide status icons, dismiss after
three seconds, and pause while hovered or focused. They never take initial focus;
manual close returns focus to the previous control. Native modal dialogs own
their message stack so feedback remains in the accessible top layer. Identical
concurrent messages coalesce, and caller teardown removes feedback and timers.
Keep read/loading states, field validation and durable transaction/payment
outcomes in their owning views.

Confirmation actions use the shared `components/ui/alert-dialog` shadcn adaptation
with native modal hosting. Focus cancellation initially, contain keyboard focus,
allow Escape cancellation, ignore backdrop clicks, and restore focus on close.
Only explicit confirmation runs the action; session and target changes discard
pending confirmation. Keep business checks and translations with the caller.

Support both light and dark themes and English and Chinese in every changed view.
Use semantic theme tokens rather than page-local color literals. Leave room for
translated labels and preserve accessible names for icon-only actions. Status
must have text or an accessible name as well as color or an icon.

Keep semantic landmarks, the skip link, visible keyboard focus, and keyboard
access to controls and scrollable tables. Dialogs and disclosures retain their
focus and dismissal behavior. Respect reduced motion for feedback and transitions;
animations must communicate state without becoming necessary to understand it.
Charts retain an exact-value alternative. Do not add external fonts, decorative
runtime dependencies, or eager feature imports to achieve a visual effect.

## Visual acceptance

`make test-e2e` serves the production SPA through the Go embedded browser fixture.
[`appearance.spec.ts`](../web/e2e/appearance.spec.ts) checks seven representative routes at 390, 768 and 1440px,
in English and Chinese, in both themes. Each route checks WCAG 2.1 AA with axe,
page overflow, CSP/console failures and unexpected external requests, then saves
a named screenshot in `web/test-results/` and attaches it to the Playwright
report. Inspect these artifacts after structural or token changes. The account
and Watchlist browser flows also save authenticated account, billing-admin and
browser notification settings. [`navigation.spec.ts`](../web/e2e/navigation.spec.ts) covers keyboard order, Escape, focus
restoration, mobile disclosure, capability-gated entries and deep links into
narrow tab lists. [`style-breakpoints.spec.ts`](../web/e2e/style-breakpoints.spec.ts)
checks that long addresses stay inside trace frames down to 320px.

For changes that span the explorer, use the [route definitions](../web/src/router.tsx)
to find affected views beyond the representative screenshots. Check linked
tabs, redirects, empty searches and missing pages. For account features,
compare signed-out, signed-in and administrator views, including direct links
when a feature is disabled. Verify that each visible action still leads
somewhere useful.

## Change workflow and review checklist

Read this guide before proposing visual changes. Prefer existing components and
foundation tokens; keep feature styling in its owning module. When changing a
global visual rule, update this guide and the affected shared implementation in
the same change, and review all affected consumers. A single page must not create
its own competing visual system. Any exception must be explicitly justified in
the PR and reconciled with this guide.

Include the following in the PR description or completion report:

- [ ] Explain the user need and how the change preserves simple, modern,
      information-first presentation; remove decoration without a clear purpose.
- [ ] Identify reused components and tokens, and justify any new shared pattern
      or global rule. Update this guide when the design contract changes.
- [ ] Check both themes and languages, readable hierarchy, precise data, and
      loading, empty, error, and persistent result states where affected.
- [ ] Review narrow, tablet, and desktop layouts, long identifiers, translated
      labels, table scrolling, and access to navigation and account controls.
- [ ] Verify keyboard operation, visible focus, accessible names, non-color status
      cues, reduced motion, and applicable accessibility scans.
- [ ] Record the applicable commands, results, inspected screenshots, and any
      evidence limits. Follow the testing guide for the required gates.

Human review determines whether a change remains simple and modern. Existing
checks verify measurable behavior; a passing scan or a saved screenshot alone
does not establish visual quality. Inspect the screenshots rather than treating
their creation as approval. Documentation-only changes require documentation and
applicable governance checks, not unrelated browser runs; they do not establish
new visual acceptance evidence.

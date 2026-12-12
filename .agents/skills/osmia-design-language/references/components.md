# Components, decisions and the units meter

## Contents

- Which element for what
- Buttons
- Component rules
- Showing decisions, state and units
- The pinned header
- Project cards
- The units meter
- A workstream's budget

## Which element for what

| Part of the page | Element |
| --- | --- |
| Sidebar, a workstream, a project, a form | `ftl-panel`, the heading naming the thing |
| A decision card | `ftl-panel variant="event"`; `variant="danger"` when the decision says work is stuck (`work-stuck`, `stalled`, `budget`) |
| The options on a decision | `ftl-choice-list` of `ftl-choice` |
| Any other action | `ftl-button` |
| Overview, Conversation, Activity and Documents | `ftl-tabs` with one `ftl-tab-panel` for the selected tab |
| A state, a count, the connection | `ftl-badge`, except for the plain text counts on the sidebar Queue row |
| The glyph on a sidebar row | `ftl-icon` |
| Units of a workstream | `ftl-power orientation="horizontal"` |
| What is running, in the top bar | A ghost `ftl-button` holding an `ftl-bar` for sessions against their limit; it opens a `popover` that holds an `ftl-panel` |
| A text field, short or long | `ftl-input`, with `multiline` for long text |
| A yes or no setting on a form | `ftl-checkbox` |
| Confirming something destructive | `ftl-dialog variant="danger"` |
| A read that failed | `ftl-alert variant="danger"` |
| A project picker | A native `select`, styled to match `ftl-input`. ftlui has no select. |

Text that changes in place under a control, such as a form's error, is a plain `p.field-error` with `role="alert"`, so it is announced when it fills.

`ftl-bar`, `ftl-shields`, `ftl-weapon`, `ftl-crew`, `ftl-resource`, `ftl-slider`, `ftl-toggle`, `ftl-tooltip` and `ftl-starfield` are in the build and unused. Use one when the page gains something it fits, not to decorate.

## Buttons

One hierarchy per view, in `ftl-button` variants:

- **Primary** (`variant="primary"`, green). The one action the view wants: Send, Start this work, Register project. At most one per region.
- **Default.** The other real choices.
- **Ghost** (`variant="ghost"`). Cancel and dismiss.
- **Danger** (`variant="danger"`). Abandon and other destruction, always behind a confirmation that names the consequence. Danger is never the default button.

`size="sm"` is for the top bar and a panel's footer. `pulse` marks a button that is waiting on the owner to undo a held state: Resume while the factory is paused, Stop while recording.

## Component rules

- An action is an `ftl-button` or an `ftl-choice`; navigation is an `<a href>`. A panel's footer holds its actions, with the subject's identifier at the far side.
- Transitions list named properties and are short. Honour `prefers-reduced-motion`. Motion answers an action; nothing animates on load.
- A dialog names the consequence in plain words and puts the danger button beside a ghost cancel. It closes on Escape as a cancel.
- Empty, loading and error states are designed. An empty state says what belongs here and what to do. A loading state keeps the layout from jumping. An error says what went wrong and how to fix it, without apologising.
- Forms share one layout: a panel, each field with its label above, the error at the end of the body, the action in the footer.
- An ftlui element's inner parts are styled only through its tokens, its documented custom properties and its `::part` names.
- Keep every existing test hook under its original name when markup changes.

## Showing decisions, state and units

- **Decisions.** The panel's heading is the kind of decision. The question comes first, in prose. The recommendation sits under it with a blue rule. Options are numbered choices: the recommended one is `variant="special"` and carries a "Recommended" badge, a destructive one is `variant="danger"`. An option that carries text opens the "Your words" field first. Revision, commit and "what was asked" details are a footnote that opens in place, the same on every card.
- **Decisions about documents.** A `shed-outcome`, `ratify`, `revision` or `intent-revision` card puts a summary block between the question and the options. On an `intent-revision` it opens with what departs from the brief, a list under an amber rule, or "Nothing departs from the brief". The manager's summary follows under the blue rule, labelled as the manager's. What ratifying spends closes the block on `ratify` and `shed-outcome`. What the agents wrote to each other is a fold, "What the agents wrote", under the options and closed. When the manager gave no summary, the block says so under a neutral rule and the fold starts open. The fold keeps the owner's choice while the board changes.
- **Documents in a card.** A ratify card carries one closed `<details>` fold per document ratifying seals (a feature's spec and plan, a hill climb's climb spec), its summary naming the document and its latest revision, grouped under each member's project name when there are several. A revision card carries one closed fold per changed document, its summary naming the document and the approved revision it is compared with, opening to a diff. Folds sit under the summary block and above the options, so with every fold closed the options are a few lines down. A fold the owner opened stays open while the board changes. While the latest revision is still being read, or could not be read, a line at the top of the fold says so and names the revision shown below it. On a phone a fold's summary is a 44px touch target.
- **A whole document.** Markdown through the page's markdown rendering. A plan as its units in plan order: the id in the mono, the title, the task, the acceptance items as a list, then depends on and footprint as label and value pairs; never its JSON. Any other JSON as its indented text in the mono, scrolling inside its well.
- **A diff.** One line per row with a sign column: `−` and the line dimmed for removed, `+` for added, inside `del` and `ins` with hidden words for a screen reader, and a red or green rule at the left edge. The sign and the words carry the change; colour only repeats it. Unchanged runs away from a change collapse to one line saying how many lines it hides, with three lines of context kept beside each change. A plan diffs per unit: a word in the display face says Added, Changed or Removed, a changed unit lists each changed field with its old and new value, a changed list field shows its items in order with each removed or added item signed and the kept ones plain, and the unchanged units are one count. A plan the service cannot read as a plan says so above its text.
- **Needs you.** Anything waiting on the owner shows the amber "needs you" badge, filled. The home view lists these decisions across all work. Sidebar rows show a state icon and an amber count: `bolt` for work in progress, `check` for a pull request that is open, `standby` for an open design session, `warning` for needs you. The icon repeats the row's state, which its title gives in words.
- **State.** A state shows as a badge with a word: blue for work in progress, yellow for waiting, amber for needs you, red for failed. A workstream panel carries its badge opposite the heading and its identifier in the footer. The connection is a badge in the top bar, and adds a sentence only when it is lost.
- **Units.** The header shows a meter per project. The project card gives the counts in words and the full list in a fold.

## The pinned header

The pinned header holds only the workgroup's name, its state badge and one wrapping row of meters. Each project name and its meter form one item. Items share a row while they fit. A long name ends in an ellipsis inside its item so the header never scrolls sideways.

The header and the `ftl-tabs` strip stay pinned on every tab. The page measures the header and sets `--ftl-tabs-sticky-top` so the `sticky` strip sits just beneath it.

## Project cards

Only Overview shows project cards, one per project, below any decisions waiting on the owner.

- Each card is an `ftl-panel` with the project name as its heading and the workstream's state badge opposite. The card shows who the project waits on, the manager's status and the build and budget figures.
- The unit counts in words come next, followed by "In progress" and the fold for all units in plan order.
- "In progress" lists the units the meter counts as in progress or stuck. Each name links to Activity filtered to that unit. The row shows the state in the display face, what the unit waits on and how often it was sent back, if at all. Omit the section when the list is empty.
- The footer holds the workstream identifier in the mono, the pull request link when there is one and Abandon. The link opens in a new tab. Abandon asks for confirmation in the danger dialog.

## The units meter

One horizontal `ftl-power` per workstream, labelled with the project, a bar per unit, grouped by state rather than plan order:

| Bar | Units |
| --- | --- |
| Powered, green | Merged |
| Ion, blue | Implementing, checking, reviewing or approved, and any unit waiting on a decision |
| Unpowered | Planned |
| Damaged, red hatch | A unit whose decision says it is stuck, or whose operation failed |

Removed units have no bar.

- The project card shows the counts in words: merged, in progress, planned, stuck. Name only states with units, as in "2 merged, 1 in progress", or say "No units yet". At every width the header meter's accessible name gives the project name and those same words.
- The units fold on the card is titled with the count. Each unit has a swatch, its name and its state in words. The fold opens by itself when the URL names one of its units, and stays as the owner left it while the board changes.
- A unit is a link that opens Activity filtered to that unit, through the URL state, and the unit in the URL is marked.
- The meter, the counts and both lists use the same mapping from a unit to a bar in `app.js`.

## A workstream's budget

Once building starts, the project card on Overview shows three label and value pairs under the status. Built says "Straight from the brief" or "From a plan of units". Time and Cost show hours and dollars spent against their limits, or say "no limit". Both turn red when either reaches its limit. The budget decision card above the project cards says so in words.

## This factory

The Projects view ends with a panel, "This factory", that lists what each part of the factory runs on, from `components` of `GET /v1/health`: the part's name, a badge with its provider in green or "off" in the default colour, and a sentence on what the part does and what is lost without it.

A sandbox of `none` is the one provider shown in red, because sessions there are held by nothing. While any machine that runs sessions has it, the top bar shows a red "No sandbox" badge beside the connection, with the machines named in its title, and the Running panel marks each such machine. On a phone the badge takes the place of the page's name so the bar still fits. A project's panel gives its checks and its CI in words.

## What is running

The top bar shows the sessions that are running now, beside Pause. Queued work is not counted.

- The strip is the hull bar, `ftl-bar`: one segment for each session the service can run at once, lit in blue for each one running, with the count in words beside it. Its colour is fixed, because an idle factory is not a damaged one. Roles are not shown in the strip. `ftl-power` stays the units meter, so the two gauges never read as the same thing.
- The strip is a button. It opens a panel, "Running", with a row for each session and check run: the role in the display face, what it works on as a link, and under it the project, how long it has run and the machine when it is not the service's own. Below the rows, each machine with its slots, once a second machine is connected.
- The panel is a `popover`, so Escape and a click outside close it, and following a link in it closes it.
- On a phone the hull bar is too wide, so the strip is one badge with the count, and the connection badge shows only when the connection is not live, so the top bar fits.

## The queue

The Queue row under Design sessions opens the factory queue. Its counts are informational, not calls for an owner decision. At the right end of the row, show plain digits for proposed designs in grey, then ready designs in green, with a small gap. Omit each count when it is zero. Name each visible count in the link’s accessible name and hover text, for example “3 proposed, 2 ready”.

- The view has two columns. On the left is the list, in queue order with the front at the top. Each row gives the title, cut to 47 characters and "…" past 48, the projects in the small dim face, all of them up to three and otherwise the first two and "…", and a badge with the status: `proposed` in grey, `ready` in green. The selected row is marked as a sidebar row is.
- On the right is the selected design: its full title, every project and the status badge, with Redesign and the step forward on the right (Mark ready for a proposal, Start for a ready design, which is the primary button). Start is offered once the brief is rendered. Under the facts, its place reads "3 of 7 in the queue", with small ghost buttons First, Up, Down and Last; a button that would not move the design is disabled. The brief is rendered beneath in a well; a brief that could not be read shows the reason and "Read the brief again", and is read again when the connection recovers. When the main pane is too narrow for two readable columns, the selected design comes first and the list follows; when the selected design's column is narrow, its actions go under its facts. Selecting another design keeps the list as it is and replaces only the selected design.
- Redesign deletes the queued design with whatever it came with, so the owner always confirms it in the danger dialog. The dialog closes when the design leaves the queue, and a confirmation for a design no longer queued sends nothing.
- The list shows only the order the service has accepted. A row never moves ahead of the service's answer, and while a move is saved the controls that started it are disabled.
- Three ways reorder a design, and each saves the place it names by the designs around it:
  - A mouse or pen drags any row, starting from a fresh press on it. The dragged row is dashed in amber while it moves, and an amber line shows the slot it lands in, only where that slot is in sight, and stays right when the list moves under a still pointer. The release saves the slot the line showed. Escape, or a release outside the visible list, changes nothing. Touch does not drag, so a finger can scroll the list.
  - First, Up, Down and Last beside the selected design, which a tap or click reaches.
  - Alt with an arrow key moves the focused row by one, and focus stays on it. While a row has keyboard focus, a line under it in the small dim face says "Alt+↑ or Alt+↓ moves it".
- A refused move shows its reason where the owner made it: under the row for a drag or a key, under the selected design's actions for its buttons. The reason stays in view when the list is redrawn or shrinks, and when the moved design has left the queue it shows above the list.
- A design session's brief bar offers "Queue this work" beside "Start this work", at the revision and plan choice on screen. Both are offered only while the session is open. A session opened by a redesign shows its brief open.

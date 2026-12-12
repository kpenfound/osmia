# Overview, Conversation, Activity and Documents

A workgroup has four tabs in one `ftl-tabs`. The strip stays pinned directly under the workgroup header while any tab scrolls.

- **Overview** is the default and opens at its top. The workgroup's open decisions waiting on the owner come first, as the same answerable cards as in Needs you. A card leaves when the owner answers it. One [project card](components.md#project-cards) per project follows, then the workgroup identifier in the mono. When nothing waits on the owner, the project cards start at the top.
- **Conversation** holds what the owner reads and answers: owner messages, manager replies and actions, images, delivery briefs, owner command outcomes, and only the latest manager status. Decision cards sit above the composer. A card the owner answered leaves an entry in the thread, from the owner, with the question dimmed above the answer, so the thread keeps what was asked and what was decided. Machine events appear only as quiet one-line milestones: workstream state changes (ratified, building, assembled, delivered) and final review results. Tapping a milestone opens Activity at that entry. Sessions, unit transitions and check runs, failed ones included, never appear here.
- **Activity** holds sessions, unit and workstream transitions with reasons, check runs, final reviews and every manager status. Consecutive runs of events fold into an "N events" line that opens in place. The only filter is by unit; there are no event-type filters. Older manager statuses recede and the latest is clearly current.
- **Documents** shows, read-only, the workgroup's brief and, under each member's project name, its spec and its plan (`plan.json`, or `climb-spec.json` for a hill climb). Each document shows its path in the mono and its revision, then the document itself in a sunken well, shown the same way as in a decision card. A document that does not exist yet says "Not drafted yet" in place of its revision. The tab re-reads the documents' revisions on every board change and fetches a document again only when its revision moved.

- Messages, briefs and markdown are prose and are set in the sans. The line above a message, with who wrote it and when, is chrome.
- A workgroup keeps its shared conversation, and each member's machine events go to that member's Activity.

## Opening a workgroup

- Choosing a tab names it in the URL. A plain workgroup link opens Overview. A link naming a unit or entry alone opens Activity filtered to the unit or at the entry. An unknown tab name opens Conversation.
- A workgroup's sidebar row opens Conversation when it carries the amber "needs you" count and Overview otherwise.
- Conversation and Activity open at the newest entry; Documents opens at its top. Activity reads every page of its history first, unless the URL names an entry, which it opens at instead. Decision cards sit at the top of Activity and Documents.

## Unread messages

While another tab is open, the Conversation tab carries a blue `ftl-badge` when there are unread messages. For each workgroup the browser remembers the `at` of the newest message the owner had on screen in Conversation. The badge counts only messages from others with a later `at`. With no time recorded, every message from others counts.

Opening Conversation clears the badge. Messages that arrive while Conversation is open count as seen.

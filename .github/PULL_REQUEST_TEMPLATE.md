<!-- Follow "Write the description" in CONTRIBUTING.md: plain summary first, no restated
diff, no working history. Agents: then apply .agents/skills/unslop/SKILL.md to the
title and body before posting. -->

## Problem

Related issue: N/A
<!-- Fixes do not need an issue. Replace N/A with a relevant existing issue.
Use "Closes #NNN" for each issue fully resolved by this PR, or
"Closes Silo-Server/<repo>#NNN" across repositories. For a feature (feat)
from an author without triage access, link an issue in this repository
labeled `accepted`. -->

Validation tasks: #NNN C1
<!-- Until 1.0 ships: v1.0 board tasks and cases this change unblocks or changes,
e.g. "unblocks #1144 C3; changes #1200 C1". Write "none" when no validation task is
affected. -->

Other clients: N/A (no client-visible change)
<!-- For visible changes, describe any gaps on Apple, Android, Roku and Web.
Link existing work or explain why a client needs no change. -->

A short plain-language summary: what goes wrong, who it affects, and what this
change does about it. Details come after.

## Approach

What changed and why this way. Mention an alternative only if a reviewer would ask
about it. Do not walk through the diff.

## Validation

One line per kind of check and its result; do not list tests by name. Name required
checks that were not run or did not pass. Include a short output excerpt only when it
explains a failure.
<!-- Do not include private domains, hostnames, IPs, Tailscale or Report Shelf URLs,
local paths, credentials, personal data, or private media details. Attach screenshots
or recordings only when the user explicitly requests them. A maintainer may end this
section with `Evidence: https://evidence.siloserver.org/r/<repo>/<topic>/`; that page
requires Silo-Server organization sign-in. -->

## Risks

Migration, compatibility, security, or operational impact, or "None identified".

## Checklist

- [ ] I read and can explain the complete diff.
- [ ] This pull request addresses one concern.
- [ ] Each test this pull request adds meets "Decide what to test" in CONTRIBUTING.md.
- [ ] The Evidence section shows every change a user can see, or says there is none.

## AI Disclosure

- Harness: exact agent harness or application, or "none"
- Tool(s): exact tool name(s), or "none"
- Model(s): exact model identifier(s) reported by each tool, or "n/a"
- Involvement: Fully AI-generated, human verified | AI-assisted | Human-written, AI-reviewed | No AI used
- Adversarial review: scope, method, findings, and resolutions, or "n/a" when this change does not require independent or adversarial review

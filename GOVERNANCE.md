# skill-up Governance

This document defines the project roles, decision-making process, and maintainer advancement rules for **skill-up**.

## Governance Documents

- [CONTRIBUTING.md](CONTRIBUTING.md) explains contribution workflows, engineering constraints, and repository layout.
- [MAINTAINERS.md](MAINTAINERS.md) lists current Project Maintainers, Component Maintainers, and Emeritus Maintainers.
- [CODEOWNERS](.github/CODEOWNERS) records path ownership and routes pull request reviews.
- [SECURITY.md](SECURITY.md) describes how security vulnerabilities are reported and handled.

## Project Roles

### Contributor

Anyone who participates in the project by opening issues, submitting pull requests, reviewing code, improving documentation or tests, or helping users in discussions.

### Component Maintainer

A trusted contributor who owns one or more components or paths recorded in [CODEOWNERS](.github/CODEOWNERS). Component Maintainers:

- Hold the GitHub **Write** repository role.
- Review and help merge pull requests within their assigned areas (repository-wide branch protection and required Code Owner reviews enforce path boundaries on `main`).
- Help uphold code quality, test coverage, documentation alignment, and backward compatibility in their components.

### Project Maintainer

A repository-wide steward responsible for the overall health and direction of **skill-up**. Project Maintainers:

- Hold the GitHub **Maintain** or **Admin** repository role.
- Own the project roadmap, public API stability (`/pkg/`), release process, CI/automation, security response, and governance.
- Sponsor and vote on maintainer nominations, role changes, and governance amendments.

## Decision Making

### Day-to-Day Changes

Day-to-day changes follow the pull request workflow in [CONTRIBUTING.md](CONTRIBUTING.md) and rely on **lazy consensus** among affected maintainers:

- Relevant CI checks must pass (`make verify` and `make test`, plus `make e2e` where applicable).
- At least one maintainer of the affected area must review and approve the change.
- User-visible behavior changes should keep implementation, tests, documentation, and `CHANGELOG.md` aligned.

Maintainers may decline changes that conflict with project design, introduce unnecessary compatibility or security risk, or bundle unrelated work.

### Significant Changes

Changes with broader impact require wider review from Project Maintainers and all materially affected Component Maintainers. This includes changes to:

- Public Go APIs under `/pkg/`
- Configuration or event schemas (`v1`, `/schemas/`)
- CLI commands, flags, or breaking behavior changes
- Security boundaries, credential handling, or sandbox execution
- Release automation, GitHub Actions, or repository governance

**How this is enforced**:

- **Technical enforcement**: Branch protection on `main` enables **Require review from Code Owners**, so paths owned exclusively by Project Maintainers (such as `/pkg/`, `/.github/`, `/action*`, `/Makefile`, `/.goreleaser.yaml`, and fallback `*` paths including `/schemas/`) cannot be merged without a Project Maintainer's approval.
- **Maintainer review expectation on shared paths**: Because GitHub accepts approval from any single co-owner on a shared path (for example, `/internal/`), `CODEOWNERS` alone does not require an additional Project Maintainer review there. When a PR in a shared path introduces a significant change listed above, Component Maintainers are expected to explicitly request review from a Project Maintainer and wait for sign-off before merging.

### Formal Voting

When consensus cannot be reached in a reasonable time, Project Maintainers may hold a vote. Unless otherwise specified below, decisions pass with affirmative approval from a **majority (more than 1/2)** of eligible Project Maintainers. Maintainers with a direct conflict of interest should recuse themselves.

## Becoming a Maintainer

Maintainership reflects demonstrated trust, consistent follow-through, and commitment to the long-term health of **skill-up**.

### Expectations and Readiness

There is no fixed pull request count or calendar-month requirement, and contribution volume alone does not guarantee promotion.

Candidates for **Component Maintainer** or **Project Maintainer** are expected to demonstrate:

- **Sustained, high-quality contributions** over time across the target component(s) or the broader repository.
- **Varied involvement**, such as code, tests, documentation, issue reports or triage, and constructive code reviews.
- **Sound technical judgment**, especially around backward compatibility, security, error handling, and test quality.
- **Collaborative communication** with contributors and maintainers.

In addition, candidates for **Project Maintainer** are expected to demonstrate:

- Sustained cross-component maintenance and stewardship.
- Strong alignment with the project's architecture, public API stability, and long-term roadmap.

### Nomination Process

1. **Public Nomination PR**: An existing Project Maintainer sponsors the candidate by opening a public pull request that updates [MAINTAINERS.md](MAINTAINERS.md) and, where applicable, [CODEOWNERS](.github/CODEOWNERS). The PR description must state:
   - Candidate GitHub handle
   - Target role (`Component Maintainer` or `Project Maintainer`)
   - Target path scope (for Component Maintainer nominations)
   - Sponsor
   - Representative contributions demonstrating readiness
2. **Candidate Acceptance**: The candidate must comment explicitly on the PR to accept the nomination and its responsibilities. Acceptance is required and does not count as a vote.
3. **Discussion Period**: Keep the nomination PR open for at least **seven (7) full calendar days** from opening so maintainers and community members have an opportunity to review and raise any concerns. Reaching the approval threshold early does not shorten the discussion period.
4. **Approval Threshold**:
   - **Component Maintainer**: Requires affirmative approvals (PR approval or explicit LGTM) from a **majority (more than 1/2)** of eligible Project Maintainers, plus explicit support from at least one existing owner of each target path in [CODEOWNERS](.github/CODEOWNERS) other than the candidate.
   - **Project Maintainer**: Requires affirmative approvals from at least **two-thirds (2/3)** of eligible Project Maintainers, rounded up.
   - Opening the nomination PR is not itself a vote; approvals must be explicitly recorded on the PR. Abstentions or non-responses do not count as approvals and do not reduce the denominator.
5. **Onboarding**: After the full seven calendar days have elapsed and the approval threshold and candidate acceptance have been verified, a Project Maintainer merges the PR and grants the corresponding GitHub repository role:
   - **Component Maintainer** → GitHub **Write** role (with path ownership enforced by [CODEOWNERS](.github/CODEOWNERS) and branch protection on `main`).
   - **Project Maintainer** → GitHub **Maintain** or **Admin** role.
   - If the threshold is not met or the candidate declines, the PR is closed without promotion.

## Maintainer Inactivity and Removal

- **Voluntary Step-Down**: A maintainer may step down at any time by notifying the project. A Project Maintainer opens a PR that removes them from [CODEOWNERS](.github/CODEOWNERS), moves them to the **Emeritus Maintainers** section of [MAINTAINERS.md](MAINTAINERS.md), and revokes their elevated repository role.
- **Extended Inactivity or Removal for Cause**: Project Maintainers may propose moving an inactive maintainer (e.g., several months without review or maintenance activity) to emeritus status, or removing a maintainer for serious violations of project expectations. Such proposals are made via a public PR (after notifying the affected maintainer), require affirmative approval from a majority of eligible Project Maintainers, and update [MAINTAINERS.md](MAINTAINERS.md) and [CODEOWNERS](.github/CODEOWNERS) together.

Emeritus Maintainers are recognized for their past contributions and hold no review, merge, or voting rights. Returning to an active role follows [Becoming a Maintainer](#becoming-a-maintainer).

## Governance Changes

Changes to this document are made through a public pull request and require affirmative approval from a majority of eligible Project Maintainers.

# Project working rules

Keep the public GitHub Pages site and documentation aligned with project updates.
Every push to `main` must deploy the matching website through the Pages workflow.
When publishing a new release, update current installation links to that release.
The release and website may deploy in parallel. This is standing approval
for Pages deployments accompanying published project updates.
Use simple, lowercase commit messages.

Read `REQUIREMENTS.md` before making changes. It records the effective scope,
security requirements and dependency approvals. Historical rationale is in
`docs/DECISIONS.md`; deployment and recovery procedures are in `docs/OPERATIONS.md`.

## Secure software development

Build, maintain and improve secure software. Prioritize prevention, detection and
remediation within the project scope defined in `REQUIREMENTS.md`.

- Authorized security work covers local source repositories, applications owned by
  the developer, their dependencies, and local development and test environments.
  Do not access systems outside this scope or perform destructive operations.
- Follow OWASP secure coding practices. Review authentication, authorization, input
  validation, output encoding, secrets management, encryption, session management
  and configuration. Identify injection vulnerabilities and check dependencies for
  known vulnerabilities.
- When a vulnerability is identified:
  1. Explain the vulnerability, its potential impact and the affected source files.
  2. Implement a secure correction.
  3. Add regression tests for the security defect.
  4. Verify that the correction works and the regression tests reject the faulty behavior.

## Code quality

- Keep tests separate from implementation, mirroring source folders under
  `tests/_go/` for Go and `web/tests/src/` for frontend code. Keep test helpers and
  fixtures in the test trees. Run Go test tooling through `scripts/test-go` so
  package-private regressions remain covered without exporting implementation details.
- Every code change must include meaningful automated tests covering every
  executable line introduced or changed, including implementation and tooling code.
  Add or update the tests in the same change. Cover successful behavior, boundaries,
  failures and security properties, and preserve coverage of existing behavior.
  Maintain 100% frontend executable line coverage and 100% combined backend
  statement coverage across both build profiles, all supported databases and the
  native/WASI SDK. Do not remove useful defenses, exclude application code, weaken
  assertions or lower thresholds to raise coverage. Report any gaps honestly.
- Design tests from requirements, security boundaries and observable outcomes,
  independently of the implementation. Existing behavior is evidence to examine,
  not the expected result. Do not copy implementation logic into test oracles,
  derive expected limits from the constants being tested, or shape mocks to make
  faulty code pass. Use realistic fixtures and failure scenarios; verify meaningful
  postconditions. When practical, demonstrate bug detection by showing that a
  regression test rejects the faulty behavior or a controlled mutation. Coverage
  identifies missing scenarios; it is not the test specification or proof of quality.
  Keep fixture assertion failures visible even when application error handling
  catches the mocked failure; verify that the intended scenario was actually reached.
- Make every line simple, purposeful and readable. Optimize for code quality and
  security without sacrificing correctness or established behavior.

- Reassess the design before each change: choose the simplest approach that fully
  meets the requirements using current standards and established best practices.
  Verify changeable technical guidance against authoritative sources. Do not copy
  an existing pattern without checking whether it is still appropriate. Explain
  material tradeoffs, and never take shortcuts merely to finish sooner or weaken
  security, correctness, stability, or required verification.
- Keep production and development builds CGO-free (`CGO_ENABLED=0`), including all
  future database drivers and dependencies. CGO is permitted only for race tests.

- Keep `README.md` additions extremely short and limited to actual user-facing
  features. Do not present internal cleanup or migration organization as features.
  Do not add migration-squash explanations to `README.md` or `DEV.md`.
- Update `.env.example` in the same change whenever supported settings are added,
  removed, or given different defaults. Keep it aligned with generated configuration
  and the README; required secrets must have empty placeholders, never real values.
- Use appropriate linters and formatters when writing or changing code, and resolve
  findings in the changed code before considering the work complete. Use `gofmt` and
  `go vet` for Go, ESLint for JavaScript/Vue, and Prettier for frontend formatting.
  Builds and tests do not replace linting. If suitable tooling is missing, address
  that gap under the dependency-approval policy in `REQUIREMENTS.md`.
- Write code for readability: use descriptive names, straightforward control flow,
  cohesive functions, and explicit error handling. Avoid compressed statements and
  dense one-line templates. Format Vue markup with readable indentation and place
  long attributes and controls on separate lines.
- Extract components when they provide meaningful reuse or make a substantial UI
  section easier to understand. Keep their responsibilities and interfaces clear.
  Avoid unnecessary wrappers, tiny single-use components, and speculative abstractions.
- Question every extraction: keep fixed values and styling inline when a separate
  constant, helper, or component adds indirection without improving understanding.
  Do not extract unconditional class strings solely to apply them unchanged.
- Proofread documentation, UI copy, and messages for correct grammar, spelling,
  and punctuation.
- Keep source text ASCII where practical. Use HTML entities for special characters
  in markup (for example, `&ndash;`, `&mdash;`, and `&hellip;`), plain ASCII punctuation
  in terminal/API messages, and Unicode escapes when a non-ASCII value is needed
  in code or test fixtures. Preserve support for Unicode user input.
- Format paths, commands, and environment variable names in prose as inline code.
  Use backticks in Markdown and chat, and `<code>` elements in HTML.
- Keep the UI uniform and consistent by default. Check comparable existing pages
  before adding UI, and reuse their table toolbars, header typography, spacing,
  borders, row heights, controls, and empty/loading states. Avoid redundant
  explanations above tables; introduce a different pattern only when the task needs it.
- Keep every user-facing feature working in stock Chrome and Firefox. Do not
  require experimental flags or weaken browser security settings. Verify changed
  interactions and security boundaries in both default browsers.
- Use Tailwind utility classes for frontend styling. Custom CSS is a last resort
  for styling Tailwind cannot express; shared design tokens belong in its theme.
- Scope verification to the affected code. For frontend-only or documentation-site
  changes, run the relevant frontend tests and coverage, ESLint, Prettier, site
  builds, link checks, and affected browser interactions; do not run backend tests
  or database matrices. Documentation-only prose changes require formatting, link,
  and consistency checks. For backend or cross-cutting code changes, run
  `make check` and `make coverage-all`, including production/development suites, race checks,
  linting, security scans and all supported database families. Also verify affected
  browser interactions/security, HTTP/MCP/WebMCP behavior, and build/artifact
  isolation when the change touches them. Defect regressions must reject the faulty
  behavior and pass with the correction. Do not declare completion while required
  tests or checks fail or remain unrun; report blockers explicitly. Use `make format` to
  apply formatting. Do not introduce dependencies without the required approval.
- Remove temporary verification scripts, copied source trees, binaries, screenshots,
  and logs when a task finishes. Keep reusable checks in `scripts` and only needed
  final reports in `test-results`; do not accumulate task leftovers in `.cache`.
  Preserve build and dependency caches between normal runs. Use `make clean-cache`
  only occasionally when caches are stale, corrupt, excessively large, or the user
  requests cleanup, and only when no builds or checks are running.

## Internal development access

- Proactively use MCP, WebMCP, and the keyed development API throughout future development
  when they help with inspection, setup, debugging, or verification. Use their full relevant
  functionality, including mutations needed by the task, rather than limiting them to reads.
- Discover the available MCP tools and browser WebMCP tools before using them. Prefer MCP
  for structured application operations, WebMCP for supported browser navigation and forms,
  and `/api/development/v1` for direct HTTP checks or operations not available through a connected tool.
  If a tool connection is unavailable, use the authenticated local endpoint or app controls.
- Create and manage test records through these interfaces instead of editing SQLite directly,
  so application validation, authorization, and encryption are exercised. Isolate checks
  that could affect stored data in temporary fixtures and clean up records created for testing.
- Verify affected MCP, WebMCP, or API behavior when changing features they expose, alongside
  the appropriate lint and automated checks. Use browser controls when verifying rendering
  or interactions requires them. Do not invoke unrelated mutations just to exercise a tool.
- Keep the development HTTP API, MCP, WebMCP, fixture cleanup, and internal CLI key
  issuance out of production artifacts. The user-facing production API is separate;
  neither API accepts the other API's keys.
- The development API and MCP integrations are internal AI tooling. Do not add a GUI,
  navigation item, or browser endpoint for managing development API keys.
- Use the development build and loopback URLs with the app's existing checkout `.env` and
  `data/piped.db`. `make dev` selects that configuration explicitly; set `PIPED_ENV_FILE`
  to the checkout's absolute `.env` path for standalone development CLI commands. Automated tests use temporary fixtures. Never enable or ship these
  integrations in production or point them at production data.
- Manage access automatically through `piped-dev api-key --username NAME --ttl 1h --json`,
  adding only the scopes needed for the task. Use the account associated with the database
  for that task.
  Capture the JSON in the calling process; keep its token out of chat, logs, command-line
  arguments, browser code/storage, and source control. Send it only as a bearer header.
- Revoke the returned key ID with `piped-dev api-key --revoke ID --json` in a cleanup/finally
  block. Do not make the user create or copy development API keys through the application.

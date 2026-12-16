# @bleephub/web

Standalone hub UI (separate product surface) — a functional GitHub-faithful clone.
Pages live in `src/pages/` and route in `src/App.tsx` (React Router 7) inside
`src/components/Shell.tsx`, which renders the global header `src/components/AppHeader.tsx`
above the routed content.

## App chrome

`AppHeader` mirrors github.com's global header: a hamburger opening a global-nav drawer
(a "GitHub" section and a bleephub-server "Operations" section), the brand, a search box,
a "+" create menu, Issues / Pull-requests quick links, a notifications bell with an
unread badge, and an avatar dropdown (profile, your repos/gists/packages/codespaces,
settings, theme toggle, sign out). The server-operational surfaces have no github.com
equivalent, so they live in the drawer's Operations section and under `/ui/admin`, not the
GitHub-shaped nav.

## Pages

When not logged in, every route redirects to `/ui/login`. Once authenticated (routes from
`src/App.tsx`):

GitHub surfaces:
- `/ui/` — dashboard (top repositories + activity feed)
- `/ui/:login` and `/ui/users/:login` — user profile
- `/ui/repos` — repositories; `/ui/:owner/:repo` — repo Code (github.com's
  `/{owner}/{repo}`, one segment below this app's `/ui/` site root; the literal
  first segments above are reserved names, listed in `src/routes.ts`) with the
  About sidebar, file
  tree, README); plus `.../issues[/:number]`, `.../pulls[/:number]`, `.../discussions[/:number]`,
  `.../actions` and `.../actions/runs/:runId`, `.../insights`, `.../projects-classic`,
  `.../security/{secret-scanning,code-scanning,dependabot,advisories}`,
  `.../settings[/branch-protection|/secrets]`, `.../labels`, `.../milestones`,
  `.../stargazers`, `.../watchers`, `.../forks`, `.../deployments`, `.../hooks/:hookId/deliveries`
- `/ui/orgs/:org` — org overview; plus `.../repos`, `.../people`, `.../teams`, `.../packages`,
  `.../rulesets`, `.../governance`, `.../copilot`, `.../hooks[/:hookId/deliveries]`
- `/ui/gists`, `/ui/packages`, `/ui/codespaces`, `/ui/migrations`, `/ui/notifications`,
  `/ui/search`, `/ui/account`

Operations (`/ui/admin*`) — bleephub-server surfaces with no github.com equivalent:
- `/ui/admin` — system-status console; `/ui/admin/{users,orgs,teams,enterprise,audit-log}`
- `/ui/workflows[/:id]` — cross-repo workflow runs; `/ui/runners`; `/ui/metrics`;
  `/ui/apps` (GitHub Apps); `/ui/oauth` (OAuth Apps)

## Embedding

`make web-build` at the repository root copies this package's `dist/` to `internal/server/dist/`, which the binary bundles via `//go:embed all:dist` (`internal/server/ui_embed.go`) and serves at `/ui/` (default `:5555`). A `-tags noui` build skips it.

## Development

- `bun run dev` — Vite dev server (`:5173`), proxying `/internal`, `/health`, `/api`, and `/login` to a running Bleephub server on `:5555`.
- `bun run build` — production bundle into `dist/`.
- `bun run preview` — serve the built bundle.
- `bun run test` — vitest run (page tests in `src/__tests__/`).
- `bun run test:e2e` — Playwright tests.
- `bun run typecheck` — `tsc --noEmit`.

The GitHub Pages site uses a separate build. From `web/`, `bun run build:pages`
builds the showcase, `/demo/` and `/storybook/` into `dist-pages/`.
`bun run storybook` opens the design catalog for development.
The demo renders the production Issues and Actions pages against browser-local
fixtures. Tour steps restore their own checkpoint, so Next, Previous and
Replay work even after visitors edit the sample data.

The package `Makefile` wraps these as `make build` / `run` / `preview` / `test` / `lint` / `clean`.

## See also

- [Bleephub README](../README.md) — development targets, ports, design system, and error UX.
- [`@bleephub/ui-core`](core/README.md) — shared components, hooks, tokens.

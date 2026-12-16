import type { GithubJob, GithubWorkflow, GithubWorkflowRun } from "../../src/types.js";

export const demoOwner = "bleephub-demo";
export const demoRepo = "harbor";
export const repoRoute = `/ui/${demoOwner}/${demoRepo}`;
export const reportNumber = 46;
export const reportTitle = "Show the runner label in the job summary";
const reportBody = "When two runners pick up similar jobs, the label helps identify which environment ran the checks.";
const now = "2026-12-10T09:30:00Z";
const finished = "2026-12-10T09:31:06Z";
const user = { id: 1, login: "mira", name: "Mira Chen", type: "User", avatar_url: "" };
const repository = {
  id: 7,
  name: demoRepo,
  full_name: `${demoOwner}/${demoRepo}`,
  default_branch: "main",
  description: "A small Go service for the Bleephub demo.",
  owner: { login: demoOwner, type: "Organization" },
  private: false,
  visibility: "public",
  has_issues: true,
  has_wiki: false,
  permissions: { admin: false, push: true, pull: true },
  stargazers_count: 7,
  subscribers_count: 3,
  forks_count: 1,
};
const labels = [
  { id: 1, name: "enhancement", color: "7057ff", description: "New feature or request" },
  { id: 2, name: "documentation", color: "bfd4f2", description: "Documentation updates" },
  { id: 3, name: "bug", color: "f9d0c4", description: "Something is broken" },
];

function issue(number: number, title: string, state: "open" | "closed", label?: (typeof labels)[number], body = "") {
  return {
    id: number,
    node_id: `ISSUE_${number}`,
    number, title, state, body, user,
    labels: label ? [label] : [],
    assignees: [],
    comments: 0,
    created_at: now,
    updated_at: now,
    closed_at: state === "closed" ? finished : null,
    state_reason: state === "closed" ? "completed" : null as string | null,
  };
}

const workflow: GithubWorkflow = {
  id: 7,
  name: "CI",
  path: ".github/workflows/ci.yml",
  state: "active",
  created_at: now,
  updated_at: now,
  badge_url: "",
};
const run: GithubWorkflowRun = {
  id: 81,
  name: workflow.name,
  display_title: "Check the pack reader",
  workflow_id: workflow.id,
  run_number: 81,
  run_attempt: 1,
  event: "push",
  status: "completed",
  conclusion: "success",
  head_branch: "main",
  head_sha: "12a4c73e1a97b3af0957d74ef764b6b32533901c",
  path: workflow.path,
  created_at: now,
  updated_at: finished,
  actor: user,
};
const job: GithubJob = {
  id: 101, run_id: run.id, run_attempt: 1, name: "test",
  status: "completed", conclusion: "success", started_at: now, completed_at: finished,
  labels: ["linux", "x64"],
  steps: ["Check out", "Run Go tests", "Record result"].map((name, index) => ({
    name, number: index + 1, status: "completed", conclusion: "success", started_at: now, completed_at: finished,
  })),
};
const logs = [
  now + " ##[group]Check out",
  now + " Fetching the main branch",
  now + " ##[endgroup]",
  now + " ##[group]Run Go tests",
  now + " $ go test ./...",
  now + " ok  example.com/harbor  0.042s",
  now + " ##[endgroup]",
  finished + " All checks passed",
].join("\n");

const respond = (value: unknown, status = 200) => Response.json(value, { status });
const missing = () => respond({ message: "This endpoint is unavailable in the demo." }, 404);
const empty = () => new Response(null, { status: 204 });
const envelope = (key: string, items: unknown[]) => respond({ total_count: items.length, [key]: items });

/** The demo entry installs this as its entire transport. It never forwards a request. */
export function createDemoTransport(checkpoint: "start" | "open" | "closed"): typeof fetch {
  const issues = [
    issue(45, "Document cache sizing for embedded deployments", "open", labels[1]),
    issue(44, "Add a health check to the container example", "open", labels[0]),
    issue(43, "Retain the selected branch on refresh", "open", labels[2]),
    issue(42, "Verify cold clones after a replica restart", "closed", labels[2]),
  ];
  if (checkpoint !== "start") issues.unshift(issue(reportNumber, reportTitle, checkpoint, labels[0], reportBody));
  let nextIssue = reportNumber + (checkpoint === "start" ? 0 : 1);
  let starred = false;
  let subscribed = false;
  let currentRun: GithubWorkflowRun | undefined = run;
  const comments = new Map<number, Array<{ id: number; event: string; user: typeof user; body: string; created_at: string; updated_at: string }>>();
  const apiRepo = `/api/v3/repos/${demoOwner}/${demoRepo}`;
  const bootstrap = `/ui-data/bootstrap/repos/${demoOwner}/${demoRepo}`;
  const viewer = `/ui-data/repos/${demoOwner}/${demoRepo}/viewer`;

  return async (input, init) => {
    const request = new Request(input instanceof Request ? input : new URL(input, location.href), init);
    request.signal.throwIfAborted();
    const { pathname, searchParams } = new URL(request.url);
    if (new URL(request.url).origin !== location.origin) return missing();
    const method = request.method;
    const get = method === "GET";

    if (get && pathname === "/api/v3/user") return respond(user);
    if (get && pathname === "/api/v3/user/orgs") return respond([]);
    if (get && pathname === `/internal/repos/${demoOwner}/${demoRepo}/actions/jobs/${job.id}/summary`) {
      return respond({ summary: "All Go tests passed on the Linux runner." });
    }
    if (get && pathname === viewer) return respond({ starred, subscribed });
    if (get && pathname === apiRepo) {
      return respond({ ...repository, stargazers_count: repository.stargazers_count + Number(starred) });
    }
    if (pathname === `/api/v3/user/starred/${demoOwner}/${demoRepo}` && (method === "PUT" || method === "DELETE")) {
      starred = method === "PUT";
      return empty();
    }
    if (pathname === `${apiRepo}/subscription` && method === "PUT") {
      subscribed = Boolean((await request.json()).subscribed);
      return respond({ subscribed, ignored: false });
    }
    if (get && pathname === bootstrap) {
      return respond({
        repo: repository, root_entries: [], readme: null, languages: null, contributors: [],
        branches: { first_page: [], total_count: 1 }, tags: { first_page: [], total_count: 0 },
        latest_release: null, latest_commit: null, pulls_open_count: 0,
        issues_open_count: issues.filter((item) => item.state === "open").length, discussions_enabled: false,
      });
    }
    if (get && pathname === "/api/v3/search/issues") {
      const query = searchParams.get("q") || "";
      const state = query.match(/\bis:(open|closed)\b/)?.[1];
      const keyword = query.replace(/(?:repo|is):\S+/g, "").trim().toLowerCase();
      const items = issues.filter((item) => (!state || item.state === state) && `${item.title} ${item.body}`.toLowerCase().includes(keyword));
      return envelope("items", items);
    }
    if (pathname === "/api/graphql" && method === "POST") {
      const { query } = await request.json() as { query?: string };
      if (query?.trim().startsWith("mutation")) return missing();
      return respond({ data: { repository: {
        pinnedIssues: { nodes: [] },
        discussionCategories: { nodes: [] },
        issue: { isPinned: false, closedByPullRequestsReferences: { nodes: [] } },
      } } });
    }
    if (get && pathname.startsWith(`${bootstrap}/issues/`)) {
      const item = issues.find(({ number }) => number === Number(pathname.slice(bootstrap.length + 8)));
      if (!item) return missing();
      const timeline = comments.get(item.number) ?? [];
      return respond({ issue: item, comments: timeline, timeline, labels, milestones: [], assignees_available: [user] });
    }
    if (!pathname.startsWith(`${apiRepo}/`)) return missing();
    const path = pathname.slice(apiRepo.length + 1);

    if (path === "issues") {
      if (get) {
        const state = searchParams.get("state") ?? "open";
        const label = searchParams.get("labels");
        return respond(issues.filter((item) => (state === "all" || item.state === state)
          && (!label || item.labels.some((entry) => entry.name === label))));
      }
      if (method === "POST") {
        const draft = await request.json() as { title?: string; body?: string; labels?: string[] };
        if (!draft.title?.trim()) return respond({ message: "An issue needs a title." }, 422);
        const item = issue(nextIssue++, draft.title, "open", labels.find(({ name }) => draft.labels?.includes(name)), draft.body);
        issues.unshift(item);
        return respond(item, 201);
      }
    }
    const match = /^issues\/(\d+)(?:\/(\w+))?$/.exec(path);
    if (match) {
      const item = issues.find(({ number }) => number === Number(match[1]));
      if (!item) return missing();
      switch (match[2]) {
        case "reactions":
        case "sub_issues":
          if (get) return respond([]);
          break;
        case "timeline":
        case "comments":
          if (get) return respond(comments.get(item.number) ?? []);
          if (match[2] === "comments" && method === "POST") {
            const { body } = await request.json() as { body: string };
            const list = comments.get(item.number) ?? [];
            const comment = { id: list.length + 1, event: "commented", user, body, created_at: now, updated_at: now };
            comments.set(item.number, [...list, comment]);
            item.comments++;
            return respond(comment, 201);
          }
          break;
        case undefined:
          if (get) return respond(item);
          if (method === "PATCH") {
            const patch = await request.json() as Partial<Pick<typeof item, "state" | "state_reason" | "title" | "body">>;
            if (patch.state === "open" || patch.state === "closed") {
              item.state = patch.state;
              item.closed_at = patch.state === "closed" ? finished : null;
              item.state_reason = patch.state_reason ?? null;
            }
            if (typeof patch.title === "string") item.title = patch.title;
            if (typeof patch.body === "string") item.body = patch.body;
            return respond(item);
          }
          break;
      }
    }
    if (get && path === "labels") return respond(labels);
    if (get && path === "assignees") return respond([user]);
    if (get && ["pulls", "milestones", "discussion_categories"].includes(path)) return respond([]);
    if (get && path === "branches") return respond([{ name: "main", commit: { sha: run.head_sha } }]);
    if (get && path === "environments") return envelope("environments", []);
    if (get && path === "actions/workflows") return envelope("workflows", [workflow]);
    if (get && (path === "actions/runs" || path === `actions/workflows/${workflow.id}/runs`)) {
      const branch = searchParams.get("branch");
      const status = searchParams.get("status");
      const event = searchParams.get("event");
      const matches = currentRun && (!branch || currentRun.head_branch === branch) &&
        (!status || currentRun.status === status) && (!event || currentRun.event === event);
      return envelope("workflow_runs", matches ? [currentRun] : []);
    }
    if (path === `actions/runs/${run.id}`) {
      if (get && currentRun) return respond(currentRun);
      if (method === "DELETE") {
        currentRun = undefined;
        return empty();
      }
    }
    if (get && currentRun && path === `actions/runs/${run.id}/jobs`) return envelope("jobs", [job]);
    if (get && currentRun && path === `actions/runs/${run.id}/pending_deployments`) return respond([]);
    if (get && currentRun && path === `actions/jobs/${job.id}/logs`) return new Response(logs);
    if (get && (path === "actions/artifacts" || path === `actions/runs/${run.id}/artifacts`)) return envelope("artifacts", []);
    if (get && path === "actions/caches") return envelope("actions_caches", []);
    if (get && path === "actions/cache/usage") return respond({ active_caches_size_in_bytes: 0, active_caches_count: 0 });
    if (get && path === `contents/${workflow.path}`) {
      return respond({ type: "file", name: "ci.yml", path: workflow.path, encoding: "base64",
        content: btoa("name: CI\non: push\njobs:\n  test:\n    runs-on: linux\n    steps:\n      - run: go test ./...\n"),
      });
    }
    return missing();
  };
}

import { describe, it, expect, vi, afterEach } from "vitest";
import { render, cleanup, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { BrowserRouter } from "react-router";
import { OverviewPage } from "../pages/OverviewPage.js";

const mockFetch = vi.fn();
globalThis.fetch = mockFetch;

function jsonResponse(data: unknown) {
  return new Response(JSON.stringify(data), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });
}

afterEach(() => {
  cleanup();
  mockFetch.mockReset();
});

function renderPage() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <QueryClientProvider client={queryClient}>
      <BrowserRouter>
        <OverviewPage />
      </BrowserRouter>
    </QueryClientProvider>,
  );
}

const healthData = { status: "ok", service: "bleephub", enterprise_slug: "bleephub" };
const workflowsData = [{
  runId: 1,
  name: "CI Build",
  repoFullName: "admin/test",
  eventName: "push",
  status: "completed",
  result: "success",
  createdAt: "2026-01-01T00:00:00Z",
  jobCount: 1,
}];
const internalMetrics = {
  workflow_submissions: 4,
  job_dispatches: 9,
  job_completions: { success: 7, failure: 2 },
  active_workflows: 0,
};
const internalStatus = {
  active_workflows: 0,
  jobs_by_status: { completed: 9 },
  connected_runners: 1,
};

function mockAllEndpoints(internalStatusCode = 200) {
  mockFetch.mockImplementation((url: string) => {
    if (url.includes("/internal/")) {
      if (internalStatusCode !== 200) {
        return Promise.resolve(
          new Response("denied", { status: internalStatusCode, statusText: "Forbidden" }),
        );
      }
      return Promise.resolve(
        jsonResponse(url.includes("/internal/metrics") ? internalMetrics : internalStatus),
      );
    }
    if (url.includes("/health")) return Promise.resolve(jsonResponse(healthData));
    if (url.includes("/ui-data/workflow-runs")) return Promise.resolve(jsonResponse(workflowsData));
    return Promise.resolve(jsonResponse({}));
  });
}

describe("OverviewPage", () => {
  it("renders the overview heading", async () => {
    mockAllEndpoints();
    renderPage();
    await waitFor(() => {
      expect(screen.getByRole("heading", { name: /system status/i })).toBeInTheDocument();
    });
  });

  it("renders health badge", async () => {
    mockAllEndpoints();
    renderPage();
    await waitFor(() => {
      expect(screen.getByText("ok")).toBeInTheDocument();
    });
  });

  it("renders metrics cards", async () => {
    mockAllEndpoints();
    renderPage();
    await waitFor(() => {
      expect(screen.getByText(/active workflows/i)).toBeInTheDocument();
      expect(screen.getAllByText("0").length).toBeGreaterThan(0);
      expect(screen.getByText(/connected runners/i)).toBeInTheDocument();
      expect(screen.getAllByText("1").length).toBeGreaterThan(0);
      // The server counts submissions but exposes no total of stored runs, so
      // the card must not claim to show one.
      expect(screen.getByText("Workflow submissions")).toBeInTheDocument();
      expect(screen.queryByText("Workflow runs")).not.toBeInTheDocument();
      expect(screen.getByText("4")).toBeInTheDocument();
    });
  });

  it("renders recent workflows table", async () => {
    mockAllEndpoints();
    renderPage();
    await waitFor(() => {
      expect(screen.getByText(/recent workflows/i)).toBeInTheDocument();
      expect(screen.getByText("CI Build")).toBeInTheDocument();
    });
  });

  it("reads the counters from the server instead of walking every repository", async () => {
    mockAllEndpoints();
    renderPage();
    await waitFor(() => {
      expect(screen.getByText(/system status/i)).toBeInTheDocument();
    });
    const urls = mockFetch.mock.calls.map((call) => String(call[0]));
    expect(urls.filter((url) => url.includes("/internal/metrics"))).toHaveLength(1);
    expect(urls.filter((url) => url.includes("/internal/status"))).toHaveLength(1);
    // The old client-side aggregate paged every repo's runs/jobs and its runners;
    // the counters now come from the server, so no runners endpoint is hit.
    expect(urls.some((url) => url.includes("/actions/runners"))).toBe(false);
  });

  it("shows the figures to a site admin", async () => {
    mockAllEndpoints();
    renderPage();
    await waitFor(() => {
      expect(screen.getByText("Workflow submissions")).toBeInTheDocument();
    });
    expect(screen.getByText("4")).toBeInTheDocument();
    expect(screen.queryByRole("note")).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("explains the figures are operator-only to a non-admin, without raising an error", async () => {
    mockAllEndpoints(403);
    renderPage();

    const note = await screen.findByRole("note");
    expect(note).toHaveTextContent(/instance diagnostics and require site admin/i);
    // A refusal is an answer, not a failure: no alert, no error banner.
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.queryByText(/Failed to load overview/i)).not.toBeInTheDocument();
    // A refusal must not break the rest of the console.
    expect(screen.getByText("Connected runners")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: /system status/i })).toBeInTheDocument();
    expect(screen.getByText("CI Build")).toBeInTheDocument();
  });

  it("raises a real error surface when the metrics fetch faults", async () => {
    mockAllEndpoints(500);
    renderPage();

    // A fault (unlike a refusal) is retried once before it settles.
    expect(
      await screen.findByText(/Failed to load overview/i, undefined, { timeout: 5000 }),
    ).toBeInTheDocument();
    expect(screen.queryByRole("note")).not.toBeInTheDocument();
  });

  it("stops polling once the server has refused", async () => {
    mockAllEndpoints(403);
    renderPage();
    await screen.findByRole("note");

    const before = mockFetch.mock.calls.filter((c) =>
      String(c[0]).includes("/internal/metrics"),
    ).length;
    await new Promise((resolve) => setTimeout(resolve, 150));
    const after = mockFetch.mock.calls.filter((c) =>
      String(c[0]).includes("/internal/metrics"),
    ).length;
    // A 403 will not change on retry; re-asking every 5s just makes noise.
    expect(after).toBe(before);
  });
});

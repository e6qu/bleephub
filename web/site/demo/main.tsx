import { useEffect, useRef, useState, type MouseEvent } from "react";
import { createRoot } from "react-dom/client";
import { MemoryRouter, Route, Routes, Link } from "react-router";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { IssuesPage } from "../../src/pages/IssuesPage.js";
import { ActionsPage } from "../../src/pages/ActionsPage.js";
import { RunDetailPage } from "../../src/pages/RunDetailPage.js";
import { clearComposerDraft } from "../../src/hooks/useComposerDraft.js";
import { issueCommentDraftKey } from "../../src/components/CommentComposer.js";
import { SiteNav } from "../navigation.js";
import { createDemoTransport, demoOwner, demoRepo, repoRoute, reportNumber, reportTitle } from "./fixtures.js";
import "../product.css";
import "../site.css";
import "./demo.css";

const issuesPath = `${repoRoute}/issues`;
const actionsPath = `${repoRoute}/actions`;
const issuePath = `${issuesPath}/${reportNumber}`;
const runTitle = "Check the pack reader";

async function waitFor<T>(find: () => T | undefined | null, signal: AbortSignal): Promise<T> {
  const deadline = AbortSignal.any([signal, AbortSignal.timeout(8_000)]);
  while (!deadline.aborted) {
    const result = find();
    if (result) return result;
    await new Promise<void>((resolve) => window.setTimeout(resolve, 40));
  }
  throw deadline.reason;
}

function findButton(root: HTMLElement, label: string) {
  return [...root.querySelectorAll<HTMLButtonElement>("button")].find((item) =>
    !item.disabled && item.textContent?.trim() === label);
}

const steps = [
  {
    label: "Browse issues",
    note: "Open the issue list for a sample Git repository.",
    path: issuesPath,
    checkpoint: "start",
    run: async (root: HTMLElement, signal: AbortSignal) => {
      await waitFor(() => findButton(root, "New issue"), signal);
    },
  },
  {
    label: "Create an issue",
    note: "Open the real issue composer, fill in a title, and submit it.",
    path: issuesPath,
    checkpoint: "start",
    run: async (root: HTMLElement, signal: AbortSignal) => {
      (await waitFor(() => findButton(root, "New issue"), signal)).click();
      const title = await waitFor(() => root.querySelector<HTMLInputElement>("#issue-title"), signal);
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set?.call(title, reportTitle);
      title.dispatchEvent(new Event("input", { bubbles: true }));
      (await waitFor(() => findButton(root, "Create issue"), signal)).click();
      await waitFor(() => root.querySelector("h1")?.textContent?.includes(reportTitle) || undefined, signal);
    },
  },
  {
    label: "Close the issue",
    note: "Mark the report as completed and watch the issue status update.",
    path: issuePath,
    checkpoint: "open",
    run: async (root: HTMLElement, signal: AbortSignal) => {
      (await waitFor(() => findButton(root, "Close issue"), signal)).click();
      await waitFor(() => findButton(root, "Reopen issue"), signal);
    },
  },
  {
    label: "Inspect a workflow run",
    note: "Open a completed workflow and inspect the runner’s job output.",
    path: actionsPath,
    checkpoint: "closed",
    run: async (root: HTMLElement, signal: AbortSignal) => {
      const link = await waitFor(() => [...root.querySelectorAll<HTMLAnchorElement>("a")].find(
        (item) => item.textContent?.trim() === runTitle,
      ), signal);
      link.click();
      const logStep = await waitFor(() => [...root.querySelectorAll<HTMLButtonElement>('button[aria-expanded="false"]')]
        .find((item) => item.textContent?.includes("Run Go tests")), signal);
      logStep.click();
    },
  },
] as const;

type Step = (typeof steps)[number];
type Visit = { step: Step; sequence: number; client: QueryClient };
type PlaybackStatus = "running" | "ready" | "failed";

function visit(step: Step, sequence: number): Visit {
  clearComposerDraft(issueCommentDraftKey(demoOwner, demoRepo, reportNumber));
  window.fetch = createDemoTransport(step.checkpoint);
  return { step, sequence, client: new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } } }) };
}

// Keep unsupported product navigation inside the sandbox and leave the site
// header links outside it. The fixture never forwards fetches to a server.
function restrictNavigation(event: MouseEvent<HTMLElement>) {
  if (!(event.target instanceof Element)) return;
  const link = event.target.closest<HTMLAnchorElement>("a[href]");
  if (!link || link.getAttribute("href")?.startsWith("/ui/")) return;
  event.preventDefault();
}

function Sandbox({ current, onStatus }: { current: Visit; onStatus: (value: PlaybackStatus) => void }) {
  const root = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const progress = new AbortController();
    const element = root.current;
    if (element) {
      void current.step.run(element, progress.signal).then(
        () => { if (!progress.signal.aborted) onStatus("ready"); },
        () => { if (!progress.signal.aborted) onStatus("failed"); },
      );
    }
    return () => {
      progress.abort();
      void current.client.cancelQueries();
      current.client.clear();
    };
  }, [current, onStatus]);

  return (
    <div className="demo-product" ref={root} onClickCapture={restrictNavigation}>
      <div className="demo-product-header"><span aria-hidden="true">⌘</span> <strong>{demoOwner} / {demoRepo}</strong></div>
      <QueryClientProvider client={current.client}>
        <MemoryRouter initialEntries={[current.step.path]}>
          <div className="demo-app-content">
            <Routes>
              <Route path="/ui/:owner/:repo/issues" element={<IssuesPage />} />
              <Route path="/ui/:owner/:repo/issues/:number" element={<IssuesPage />} />
              <Route path="/ui/:owner/:repo/actions" element={<ActionsPage />} />
              <Route path="/ui/:owner/:repo/actions/runs/:runId" element={<RunDetailPage />} />
              <Route path="*" element={<div className="demo-unsupported">
                <h3>Explore Issues and Actions</h3>
                <p>The demo includes these two areas of the sample repository.</p>
                <p><Link to={issuesPath}>Issues</Link> · <Link to={actionsPath}>Actions</Link></p>
              </div>} />
            </Routes>
          </div>
        </MemoryRouter>
      </QueryClientProvider>
    </div>
  );
}

function Demo() {
  const [index, setIndex] = useState(0);
  const [current, setCurrent] = useState(() => visit(steps[0], 0));
  const [status, setStatus] = useState<PlaybackStatus>("running");
  const [playing, setPlaying] = useState(false);
  const last = index === steps.length - 1;

  function goTo(next: number) {
    const step = steps[next];
    if (!step) return;
    setStatus("running");
    setIndex(next);
    setCurrent(visit(step, current.sequence + 1));
  }

  useEffect(() => {
    if (!playing || status === "running") return;
    if (last || status === "failed") {
      setPlaying(false);
      return;
    }
    const next = steps[index + 1];
    if (!next) return;
    const timer = window.setTimeout(() => {
      setStatus("running");
      setIndex(index + 1);
      setCurrent(visit(next, current.sequence + 1));
    }, 3_800);
    return () => window.clearTimeout(timer);
  }, [current.sequence, index, last, playing, status]);

  return (
    <div className="showcase demo">
      <SiteNav page="demo" />
      <main className="site-wrap demo-layout">
        <a className="demo-back" href="../">← Back to showcase</a>
        <div className="demo-heading">
          <h1>Try Bleephub</h1>
          <p>Follow the tour or explore the sample repository yourself. Changes stay in this demo.</p>
        </div>
        <div className="demo-columns">
          <aside className="demo-guide" aria-label="Tour controls">
            <ol>
              {steps.map((step, position) => (
                <li key={step.label}>
                  <button type="button" aria-current={position === index ? "step" : undefined} onClick={() => { setPlaying(false); goTo(position); }}>
                    <span className="step-number">{position + 1}</span> {step.label}
                  </button>
                </li>
              ))}
            </ol>
            <div className="demo-step-detail">
              <h2>{current.step.label}</h2>
              <p>{current.step.note}</p>
              <p role="status">{status === "running" ? "Running this step…" : status === "failed" ? "The step could not finish. Replay it or explore the UI." : "Step ready"}</p>
            </div>
            <div className="demo-controls">
              <button type="button" className="site-button" disabled={index === 0} onClick={() => { setPlaying(false); goTo(index - 1); }}>← Previous</button>
              <button type="button" className="site-button" disabled={last} onClick={() => { setPlaying(false); goTo(index + 1); }}>Next →</button>
              <button type="button" className="site-button" onClick={() => { setPlaying(false); goTo(index); }}>Replay step</button>
              <button type="button" className="site-button site-primary" onClick={() => {
                if (!playing && (last || status === "failed")) goTo(0);
                setPlaying(!playing);
              }}>{playing ? "Pause tour" : last ? "Restart tour" : "Play tour"}</button>
            </div>
          </aside>
          <Sandbox key={current.sequence} current={current} onStatus={setStatus} />
        </div>
      </main>
    </div>
  );
}

createRoot(document.getElementById("showcase")!).render(<Demo />);

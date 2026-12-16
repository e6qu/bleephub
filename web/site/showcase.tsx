import { useState } from "react";
import { createRoot } from "react-dom/client";
import { SiteNav, repositoryURL } from "./navigation.js";
import "./site.css";

const layers = [
  { title: "Push", detail: "Stock Git", command: "git push origin main", kind: "push" },
  { title: "Commit", detail: "Pack + refs", command: "POST /git-receive-pack", kind: "commit" },
  { title: "Serve", detail: "Cold replica", command: "git clone /repository.git", kind: "serve" },
] as const;

const interfaces = [
  { name: "Git", detail: "Push and clone over smart HTTP or SSH. Keep repositories in memory, on disk, or in object storage." },
  { name: "API", detail: "Point gh, Octokit, or go-github at the REST and GraphQL endpoints." },
  { name: "Actions", detail: "Connect an official Actions runner to execute workflows on your infrastructure." },
];

function GitTrace() {
  const [selected, setSelected] = useState(0);
  const layer = layers[selected] ?? layers[0];
  return (
    <section className="git-trace" aria-label="A Git push through Bleephub">
      <div className="trace-heading"><span>Git request trace</span><code>refs/heads/main</code></div>
      <div className="trace-canvas" data-stage={layer.kind} aria-hidden="true">
        <div className="trace-grid">
          <i className="trace-rail trace-main" />
          <i className="trace-rail trace-branch" />
          <i className="trace-rail trace-merge" />
          <i className="trace-node origin" />
          <i className="trace-node branch" />
          <i className="trace-node commit" />
          <i className="trace-node replica" />
          <span className="trace-label trace-client">client</span>
          <span className="trace-label trace-bucket">object store</span>
          <span className="trace-label trace-replica">replica</span>
        </div>
      </div>
      <div className="trace-command" aria-live="polite"><span aria-hidden="true">❯</span> <code>{layer.command}</code></div>
      <ol className="trace-steps">
        {layers.map((step, index) => (
          <li key={step.kind}>
            <button type="button" aria-pressed={selected === index} onClick={() => setSelected(index)}>
              <strong>{step.title}</strong><span>{step.detail}</span>
            </button>
          </li>
        ))}
      </ol>
    </section>
  );
}

function Showcase() {
  return (
    <div className="showcase">
      <SiteNav page="home" />
      <main>
        <div className="hero">
          <div className="site-wrap hero-inner">
            <div className="hero-copy">
              <p className="eyebrow"><span aria-hidden="true" /> Open-source developer infrastructure</p>
              <h1>Your tools.<br />Your Git server.</h1>
              <p className="hero-intro">Bleephub runs Git, GitHub-compatible APIs, and a web UI from one Go binary.</p>
              <div className="site-actions">
                <a className="site-button site-primary" href="./demo/">Try the demo <span aria-hidden="true">→</span></a>
                <a className="site-button site-secondary" href={`${repositoryURL}#quick-start`}>Get started</a>
              </div>
            </div>
            <GitTrace />
          </div>
        </div>
        <section className="site-wrap interface-section" aria-labelledby="interface-title">
          <h2 id="interface-title">Use the tools you already know.</h2>
          <div className="interfaces">
            {interfaces.map(({ name, detail }) => (
              <article key={name}><h3>{name}</h3><p>{detail}</p></article>
            ))}
          </div>
        </section>
        <section className="site-wrap catalog-section" aria-labelledby="catalog-title">
          <div><h2 id="catalog-title">Inside the interface</h2><p>Explore the shared components and see how their tokens change with the theme.</p></div>
          <a className="site-button site-secondary" href="./storybook/">Open Storybook <span aria-hidden="true">↗</span></a>
        </section>
      </main>
      <footer className="site-wrap site-footer"><strong>Bleephub</strong><a href={`${repositoryURL}/blob/main/LICENSE`}>AGPL-3.0</a></footer>
    </div>
  );
}

createRoot(document.getElementById("showcase")!).render(<Showcase />);

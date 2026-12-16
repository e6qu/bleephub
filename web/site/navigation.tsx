import logo from "../public/favicon.svg";

export const repositoryURL = "https://github.com/e6qu/bleephub";

export function SiteNav({ page }: { page: "home" | "demo" }) {
  const home = page === "home" ? "./" : "../";
  return (
    <header className="site-bar">
      <div className="site-wrap site-bar-inner">
        <a className="wordmark" href={home} aria-label="Bleephub showcase">
          <img src={logo} alt="" width="31" height="31" />
          <span>bleephub</span>
        </a>
        <nav className="site-links" aria-label="Project">
          <a href={`${home}demo/`} aria-current={page === "demo" ? "page" : undefined}>Demo</a>
          <a href={`${home}storybook/`}>Storybook</a>
          <a href={repositoryURL}>Source <span aria-hidden="true">↗</span></a>
        </nav>
      </div>
    </header>
  );
}

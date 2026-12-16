import { useLayoutEffect, useRef, useState } from "react";
import type { Meta, StoryObj } from "@storybook/react-vite";

const meta = { title: "Design language" } satisfies Meta;
export default meta;

const colors = [
  ["Canvas", "--color-bg"],
  ["Subtle canvas", "--color-bg-subtle"],
  ["Surface", "--color-surface-raised"],
  ["Text", "--color-fg"],
  ["Muted text", "--color-fg-muted"],
  ["Border", "--color-border"],
  ["Accent", "--color-accent"],
  ["Success", "--color-status-ok"],
  ["Warning", "--color-status-warn"],
  ["Error", "--color-status-error"],
] as const;

const otherTokens = [
  ["Body type", "--font-sans"],
  ["Code type", "--font-mono"],
  ["Control radius", "--radius-sm"],
  ["Panel radius", "--radius-md"],
  ["Popover shadow", "--shadow-floating"],
  ["Motion easing", "--ease-out-quint"],
] as const;

function ThemeTokens({ dark }: { dark: boolean }) {
  const panel = useRef<HTMLElement>(null);
  const [values, setValues] = useState<Record<string, string>>({});
  useLayoutEffect(() => {
    if (!panel.current) return;
    const tokens = getComputedStyle(panel.current);
    setValues(Object.fromEntries([...colors, ...otherTokens].map(([, token]) => [token, tokens.getPropertyValue(token).trim()])));
  }, []);

  return (
    <section ref={panel} className={dark ? "token-panel dark" : "token-panel"} aria-label={dark ? "Dark theme" : "Light theme"}>
      <h2>{dark ? "Dark theme" : "Light theme"}</h2>
      <dl className="token-colors">
        {colors.map(([label, variable]) => (
          <div className="token-color" key={variable}>
            <span className="token-swatch" style={{ backgroundColor: `var(${variable})` }} aria-hidden="true" />
            <dt>{label}</dt>
            <dd><code>{variable}</code><br /><code>{values[variable]}</code></dd>
          </div>
        ))}
      </dl>
      <dl className="token-list">
        {otherTokens.map(([label, variable]) => (
          <div key={variable}><dt>{label} <code>{variable}</code></dt><dd><code>{values[variable]}</code></dd></div>
        ))}
      </dl>
    </section>
  );
}

export const Tokens: StoryObj<typeof meta> = {
  render: () => (
    <article className="story-notes">
      <h1>Bleephub design language</h1>
      <p>Use a clear surface hierarchy, familiar repository controls, and text alongside status colors. System fonts carry the UI and monospace distinguishes code, commands, and identifiers.</p>
      <p>These values come from the production stylesheet. Both themes share the same token names.</p>
      <div className="theme-grid"><ThemeTokens dark={false} /><ThemeTokens dark /></div>
      <p><a href="../" target="_top">Back to the showcase</a></p>
    </article>
  ),
};

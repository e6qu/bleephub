import { chromium, expect } from "@playwright/test";

const base = new URL(process.argv[2] ?? "http://127.0.0.1:4173/bleephub/");
const browser = await chromium.launch();
try {
  const page = await browser.newPage({ viewport: { width: 1440, height: 980 } });
  const errors = [];
  const backendRequests = [];
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("request", (request) => {
    if (/^\/(?:api|ui-data|internal)\//.test(new URL(request.url()).pathname)) {
      backendRequests.push(request.url());
    }
  });

  await page.goto(base.href);
  await expect(page.getByRole("heading", { name: "Your tools. Your Git server." })).toBeVisible();
  await page.getByRole("button", { name: "Commit Pack + refs" }).click();
  await expect(page.getByText("POST /git-receive-pack")).toBeVisible();
  await page.getByRole("button", { name: "Serve Cold replica" }).click();
  await expect(page.getByText("git clone /repository.git")).toBeVisible();

  await page.setViewportSize({ width: 390, height: 844 });
  await expect(page.getByRole("link", { name: "Try the demo" })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  await page.setViewportSize({ width: 1440, height: 980 });

  await page.getByRole("link", { name: "Try the demo" }).click();
  await expect(page).toHaveURL(new URL("demo/", base).href);
  await expect(page.getByText("Verify cold clones after a replica restart")).not.toBeVisible();
  await expect(page.getByText("Document cache sizing for embedded deployments")).toBeVisible();
  const next = page.getByRole("button", { name: "Next →", exact: true });
  const previous = page.getByRole("button", { name: "← Previous", exact: true });
  const report = page.getByRole("heading", { name: "Show the runner label in the job summary #46" });
  await expect(previous).toBeDisabled();
  await next.click();
  await expect(report).toBeVisible();
  await expect(page.getByRole("button", { name: "Close issue", exact: true })).toBeVisible();
  await next.click();
  await expect(page.getByRole("button", { name: "Reopen issue", exact: true })).toBeVisible();
  await previous.click();
  await expect(report).toBeVisible();
  await expect(page.getByRole("button", { name: "Close issue", exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Replay step", exact: true }).click();
  await expect(report).toBeVisible();
  await page.getByRole("button", { name: "Inspect a workflow run" }).click();
  await expect(page.getByRole("heading", { name: /CI #81/ })).toBeVisible();
  await expect(page.getByText("$ go test ./...")).toBeVisible();
  await expect(page.getByRole("status").filter({ hasText: "Step ready" })).toBeVisible();
  await page.getByRole("link", { name: "Back to showcase" }).click();
  await expect(page).toHaveURL(base.href);
  expect(backendRequests).toEqual([]);

  await page.getByRole("link", { name: "Open Storybook" }).click();
  await expect(page.locator("#storybook-preview-iframe")).toBeVisible();
  expect(new URL(page.url()).pathname).toBe(new URL("storybook/", base).pathname);
  const tokens = new URL("storybook/iframe.html?id=design-language--tokens&viewMode=story", base);
  await page.goto(tokens.href);
  await expect(page.getByRole("heading", { name: "Bleephub design language" })).toBeVisible();
  for (const [theme, background] of [["Light theme", "rgb(255, 255, 255)"], ["Dark theme", "rgb(13, 17, 23)"]]) {
    const swatch = page.getByRole("region", { name: theme }).locator(".token-color")
      .filter({ has: page.getByText("--color-bg", { exact: true }) }).locator(".token-swatch");
    await expect(swatch).toHaveCSS("background-color", background);
  }
  await page.goto(new URL("storybook/iframe.html?id=controls--dialog&viewMode=story", base).href);
  await page.getByRole("button", { name: "New issue" }).click();
  const dialog = page.getByRole("dialog", { name: "New issue" });
  await expect(dialog).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
  await expect(page.getByRole("button", { name: "New issue" })).toBeFocused();
  expect(errors).toEqual([]);
} finally {
  await browser.close();
}

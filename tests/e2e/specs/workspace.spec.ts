import { expect, test } from "../fixtures";

test("register server, browse object tree, query SQL workbench, and rollout change ticket", async ({
  page,
  appURL,
}) => {
  // Bootstrap administrator
  await page.goto(appURL);
  await page.getByLabel("Username").fill("admin");
  await page.getByLabel("Password").fill("admin888");
  await page.getByRole("button", { name: "Create account" }).click();
  await expect(page).toHaveURL(/\/servers$/);

  // 1. Register a PostgreSQL server with connection verification
  await page.getByRole("button", { name: "Add first server" }).click();
  await expect(page).toHaveURL(/\/servers\/new$/);

  await page.getByLabel("Display name").fill("Primary Cluster");
  await page.getByLabel("Host").fill("pg-primary.internal");
  await page.locator("#admin-password").fill("admin-secret");
  await page.locator("#query-password").fill("reader-secret");
  await page.getByRole("button", { name: "Test connection" }).click();
  await expect(page.getByText("Verified", { exact: true })).toBeVisible();

  await page.getByRole("button", { name: "Register server" }).click();
  await expect(page).toHaveURL(/\/servers\/[0-9-]+$/);
  await expect(page.getByRole("heading", { name: "Primary Cluster" })).toBeVisible();

  // 2. Multi-level Databases object tree -> Table structure & data preview
  await page.getByRole("link", { name: "Databases", exact: true }).click();
  await expect(page).toHaveURL(/\/databases$/);
  await page.locator('[role="tree"]').getByRole("link", { name: /customers/ }).click();
  await expect(page.getByRole("heading", { name: "public.customers" })).toBeVisible();

  await page.getByRole("tab", { name: "Data preview" }).click();
  await expect(page.getByText("lin.mei@acme.io")).toBeVisible();

  // 3. Carry preview query into read-only SQL workbench, then block DML and carry into Ticket
  await page.getByRole("button", { name: "Open in SQL workbench" }).click();
  await expect(page).toHaveURL(/\/sql$/);
  await page.getByRole("button", { name: "Run read-only query" }).click();
  await expect(page.getByText("lin.mei@acme.io")).toBeVisible();

  await page.getByLabel("SQL query editor").fill("UPDATE public.orders SET status = 'paid' WHERE id = 90043;");
  await page.getByRole("button", { name: "Run read-only query" }).click();
  await expect(page.getByText(/blocked in read-only workbench/)).toBeVisible();

  await page.getByRole("button", { name: "Carry into new Ticket" }).click();
  await expect(page).toHaveURL(/\/tickets\/new$/);
  await expect(page.getByText("All policy checks passed")).toBeVisible();

  await page.getByLabel("Change reason / issue reference").fill("Wire payment settled");
  await page.getByRole("button", { name: "Create & rollout now" }).click();
  await expect(page).toHaveURL(/\/tickets\/tkt_104$/);
  await expect(page.getByText("Committed")).toBeVisible();
});

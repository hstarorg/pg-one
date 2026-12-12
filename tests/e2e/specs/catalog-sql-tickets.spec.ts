import { expect, test, uniqueSuffix } from "../fixtures";

test("create database and schema, preview rows, run read-only SQL workbench, and execute change ticket", async ({
  authedPage: page,
  workspace,
}) => {
  const suffix = uniqueSuffix();
  const dbName = `billing_${suffix}`;
  const schemaName = `ledger_${suffix}`;

  // 1. Real PostgreSQL Databases object tree -> Create database & schema via queued Catalog UI tickets
  await page.getByRole("link", { name: "Databases", exact: true }).click();
  await expect(page).toHaveURL(/\/databases$/);

  await page.getByRole("button", { name: "+ New database" }).click();
  await page.getByLabel("Database name").fill(dbName);
  await page.getByRole("button", { name: "Create database" }).click();
  await expect(page).toHaveURL(/\/databases\/dbr_[0-9a-f]+$/);
  await expect(page.getByRole("heading", { name: dbName })).toBeVisible();

  await page.getByRole("button", { name: "+ New schema" }).click();
  await page.getByLabel("Schema name").fill(schemaName);
  await page.getByRole("button", { name: "Create schema" }).click();
  await expect(page.getByRole("heading", { name: schemaName })).toBeVisible();

  // 2. Inspect live public.customers table structure + READ ONLY data preview
  await page.locator('[role="tree"]').getByRole("link", { name: /customers/ }).click();
  await expect(page.getByRole("heading", { name: "public.customers" })).toBeVisible();

  await page.getByRole("tab", { name: "Data preview" }).click();
  await expect(page.getByText("lin.mei@acme.io")).toBeVisible();

  // 3. Carry preview query into read-only SQL workbench, block DML, and carry DML into two-step Ticket
  await page.getByRole("button", { name: "Open in SQL workbench" }).click();
  await expect(page).toHaveURL(/\/sql$/);
  await page.getByRole("button", { name: "Run read-only query" }).click();
  await expect(page.getByText("lin.mei@acme.io")).toBeVisible();
  await expect(page.getByText(`role: ${workspace.pg.adminUsername}`)).toBeVisible();

  await page
    .getByLabel("SQL query editor")
    .fill("UPDATE public.customers SET plan = 'pro' WHERE email = 'lin.mei@acme.io';");
  await page.getByRole("button", { name: "Run read-only query" }).click();
  await expect(page.getByText(/blocked in read-only workbench/)).toBeVisible();
  await expect(page.getByText("rejected", { exact: true }).first()).toBeVisible();

  await page.getByRole("button", { name: "Carry into new Ticket" }).click();
  await expect(page).toHaveURL(/\/tickets\/new$/);
  await expect(page.getByText("All policy checks passed")).toBeVisible();

  await page.getByLabel("Change reason / issue reference").fill("Upgrade customer plan to pro");
  await page.getByRole("button", { name: "Create ticket" }).click();
  await expect(page).toHaveURL(/\/tickets\/tkt_[0-9a-f]+$/);
  await expect(page.getByText("Ready to execute")).toBeVisible();

  await page.getByRole("button", { name: "Execute ticket…" }).first().click();
  await page.getByRole("button", { name: "Confirm & execute now" }).click();
  await expect(page.getByText("Succeeded", { exact: true })).toBeVisible();
  await expect(page.getByText("Committed", { exact: true })).toBeVisible();
  await expect(page.getByText("1 row(s)")).toBeVisible();

  // 4. Verify Catalog UI mutations were also logged in Tickets list with Catalog UI badge
  await page.getByRole("navigation", { name: "Server modules" }).getByRole("link", { name: "Tickets", exact: true }).click();
  await expect(page).toHaveURL(/\/tickets$/);
  await expect(page.getByText("Catalog UI").first()).toBeVisible();
});

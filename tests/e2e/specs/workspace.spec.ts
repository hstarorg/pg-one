import { expect, test } from "../fixtures";

test("register real PostgreSQL server, update settings, browse object tree, query SQL workbench, rollout change ticket, and retire", async ({
  page,
  appURL,
}) => {
  const pgHost = process.env.PGONE_TEST_PG_HOST ?? "127.0.0.1";
  const pgPort = process.env.PGONE_TEST_PG_PORT ?? "5432";
  const pgDb = process.env.PGONE_TEST_PG_DATABASE ?? "postgres";
  const adminUser = process.env.PGONE_TEST_PG_ADMIN_USER ?? "pgone_admin";
  const adminPass = process.env.PGONE_TEST_PG_ADMIN_PASSWORD ?? "admin-secret-123";
  const queryUser = process.env.PGONE_TEST_PG_QUERY_USER ?? "pgone_reader";
  const queryPass = process.env.PGONE_TEST_PG_QUERY_PASSWORD ?? "reader-secret-123";

  // Bootstrap administrator
  await page.goto(appURL);
  await page.getByLabel("Username").fill("admin");
  await page.getByLabel("Password").fill("admin888");
  await page.getByRole("button", { name: "Create account" }).click();
  await expect(page).toHaveURL(/\/servers$/);

  // 1. Register a real PostgreSQL server with live connection verification
  await page.getByRole("button", { name: "Add first server" }).click();
  await expect(page).toHaveURL(/\/servers\/new$/);

  await page.getByLabel("Display name").fill("Primary Cluster");
  await page.getByLabel("Host").fill(pgHost);
  await page.getByLabel("Port").fill(pgPort);
  await page.getByLabel("Maintenance database").fill(pgDb);
  await page.getByLabel("Admin role").fill(adminUser);
  await page.locator("#admin-password").fill(adminPass);
  await page.getByLabel("Query role").fill(queryUser);
  await page.locator("#query-password").fill(queryPass);

  await page.getByRole("button", { name: "Test connection" }).click();
  await expect(page.getByText("Verified", { exact: true })).toBeVisible();
  await expect(page.getByText(/PostgreSQL \d+/)).toBeVisible();

  await page.getByRole("button", { name: "Register server" }).click();
  await expect(page).toHaveURL(/\/servers\/srv_[0-9a-f]+$/);
  await expect(page.getByRole("heading", { name: "Primary Cluster" })).toBeVisible();

  // Re-test stored encrypted connection on Overview page
  await page.getByRole("button", { name: "Re-test connection" }).click();
  await expect(page.getByText("Connected", { exact: true })).toBeVisible();

  // 2. Test connection on Server Settings (catch wrong connection password first, then verify stored password & save rename)
  await page.getByRole("link", { name: "Settings", exact: true }).click();
  await expect(page).toHaveURL(/\/settings$/);

  await page.getByLabel("Admin connection password").fill("wrong-password-check");
  await page.getByRole("button", { name: "Test connection" }).click();
  await expect(page.getByText("Failed", { exact: true })).toBeVisible();
  await expect(page.getByText(/Probe failed at AUTH stage/)).toBeVisible();

  await page.getByLabel("Admin connection password").fill("");
  await page.getByRole("button", { name: "Test connection" }).click();
  await expect(page.getByText("Verified", { exact: true })).toBeVisible();

  await page.getByLabel("Display name").fill("Primary Production PG");
  await page.getByRole("button", { name: "Save connection settings" }).click();
  await expect(page.getByText(/Settings verified, saved/)).toBeVisible();
  await expect(page.getByText("server.settings.updated")).toBeVisible();

  await page.reload();
  await expect(page.getByLabel("Display name")).toHaveValue("Primary Production PG");
  await expect(page.getByText("server.registered")).toBeVisible();

  // 3. Real PostgreSQL Databases object tree -> Create database & schema -> Table structure & live data preview
  await page.getByRole("link", { name: "Databases", exact: true }).click();
  await expect(page).toHaveURL(/\/databases$/);

  await page.getByRole("button", { name: "+ New database" }).click();
  await page.getByLabel("Database name").fill("billing_e2e");
  await page.getByRole("button", { name: "Create database" }).click();
  await expect(page).toHaveURL(/\/databases\/dbr_[0-9a-f]+$/);
  await expect(page.getByRole("heading", { name: "billing_e2e" })).toBeVisible();

  await page.getByRole("button", { name: "+ New schema" }).click();
  await page.getByLabel("Schema name").fill("ledger_ops");
  await page.getByRole("button", { name: "Create schema" }).click();
  await expect(page.getByRole("heading", { name: "ledger_ops" })).toBeVisible();

  // Inspect live public.customers table structure + READ ONLY data preview in postgres database
  await page.locator('[role="tree"]').getByRole("link", { name: /customers/ }).click();
  await expect(page.getByRole("heading", { name: "public.customers" })).toBeVisible();

  await page.getByRole("tab", { name: "Data preview" }).click();
  await expect(page.getByText("lin.mei@acme.io")).toBeVisible();

  // 4. Carry preview query into live read-only SQL workbench, verify query history, block DML, and carry into Ticket
  await page.getByRole("button", { name: "Open in SQL workbench" }).click();
  await expect(page).toHaveURL(/\/sql$/);
  await page.getByRole("button", { name: "Run read-only query" }).click();
  await expect(page.getByText("lin.mei@acme.io")).toBeVisible();
  await expect(page.getByText(`role: ${queryUser}`)).toBeVisible();

  await page.getByLabel("SQL query editor").fill("UPDATE public.customers SET plan = 'pro' WHERE email = 'lin.mei@acme.io';");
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

  // 5. Roles & Grants: create LOGIN role with SCRAM-SHA-256, apply app_ro template, and inspect live ACLs + search_path
  await page.getByRole("link", { name: "Roles & Grants", exact: true }).click();
  await expect(page).toHaveURL(/\/roles$/);

  await page.getByRole("button", { name: "Create role" }).click();
  await page.getByLabel("Role name").fill("reporting_bot_e2e");
  await page.getByLabel("Initial password").fill("ReportBot88!");
  await page.getByRole("button", { name: "Create role", exact: true }).last().click();
  await expect(page).toHaveURL(/\/roles\/\d+$/);
  await expect(page.getByRole("heading", { name: "reporting_bot_e2e" })).toBeVisible();

  await page.getByRole("button", { name: "Grant template" }).click();
  await page.getByRole("button", { name: /app_ro/ }).click();
  await page.getByRole("button", { name: "Execute grant manifest" }).click();
  await expect(page.getByText(/Applied app_ro template/)).toBeVisible();
  await expect(page.getByText(/app_ro · Read-Only Query/)).toBeVisible();
  await expect(page.getByText(/Auto-inherited future objects:/)).toBeVisible();
  await expect(page.getByText(/search_path=/).first()).toBeVisible();

  // 6. Retire server connection and return to empty state
  await page.getByRole("link", { name: "Settings", exact: true }).click();
  await page.getByRole("checkbox", { name: "Confirm no active jobs are running" }).click();
  await page.getByRole("button", { name: "Retire server" }).click();
  await expect(page).toHaveURL(/\/servers$/);
  await expect(page.getByRole("heading", { name: "No PostgreSQL servers registered yet" })).toBeVisible();
});

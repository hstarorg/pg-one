import { expect, getPgTestTarget, test } from "../fixtures";

test("register PostgreSQL server via UI, verify connection diagnostics, update settings, and retire", async ({
  page,
  appURL,
}) => {
  const pg = getPgTestTarget();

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
  await page.getByLabel("Host").fill(pg.host);
  await page.getByLabel("Port").fill(String(pg.port));
  await page.getByLabel("Maintenance database").fill(pg.database);
  await page.getByLabel("Admin role").fill(pg.adminUsername);
  await page.locator("#admin-password").fill(pg.adminPassword);

  await page.getByRole("button", { name: "Test connection" }).click();
  await expect(page.getByText("Verified", { exact: true })).toBeVisible();
  await expect(page.getByText(/PostgreSQL \d+/)).toBeVisible();

  await page.getByRole("button", { name: "Register server" }).click();
  await expect(page).toHaveURL(/\/servers\/srv_[0-9a-f]+$/);
  await expect(page.getByRole("heading", { name: "Primary Cluster" })).toBeVisible();

  // Re-test stored encrypted connection on Overview page
  await page.getByRole("button", { name: "Re-test connection" }).click();
  await expect(page.getByText("Connected", { exact: true })).toBeVisible();

  // 2. Server Settings: reject wrong password at AUTH stage, verify stored secret, and save rename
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

  // 3. Retire server connection and return to empty state
  await page.getByRole("checkbox", { name: "Confirm no active jobs are running" }).click();
  await page.getByRole("button", { name: "Retire server" }).click();
  await expect(page).toHaveURL(/\/servers$/);
  await expect(page.getByRole("heading", { name: "No PostgreSQL servers registered yet" })).toBeVisible();

  await page.getByRole("link", { name: /Primary Production PG.*View history/ }).click();
  await expect(page).toHaveURL(/\/servers\/srv_[0-9a-f]+\/history$/);
  await expect(page.getByRole("heading", { name: "Primary Production PG" })).toBeVisible();
  await page.getByRole("tab", { name: "Audit events" }).click();
  await expect(page.getByText("server.retired", { exact: true })).toBeVisible();
});

test("enables dedicated query role in settings, switches SQL session mode, and filters audit events", async ({
  authedPage: page,
  workspace,
}) => {
  const { pg } = workspace;

  // 1. Server Settings: enable dedicated read-only query role & verify 4-stage probe
  await page.getByRole("link", { name: "Settings", exact: true }).click();
  await expect(page).toHaveURL(/\/settings$/);

  await page.getByRole("checkbox", { name: /Use separate read-only query connection role/ }).click();
  await page.getByRole("textbox", { name: "Query connection role" }).fill(pg.queryUsername);
  await page.getByLabel("Query connection password", { exact: true }).fill(pg.queryPassword);

  await page.getByRole("button", { name: "Test connection" }).click();
  await expect(page.getByText("Verified", { exact: true })).toBeVisible();
  await expect(page.getByText("4. Query role")).toBeVisible();

  await page.getByRole("button", { name: "Save connection settings" }).click();
  await expect(page.getByText(/Settings verified, saved/)).toBeVisible();

  // 2. Filter Server operation audit events by category and outcome
  await page.getByRole("combobox", { name: "Filter audit events by category" }).click();
  await page.getByRole("option", { name: "Server" }).click();
  await page.getByRole("combobox", { name: "Filter audit events by outcome" }).click();
  await page.getByRole("option", { name: "Succeeded" }).click();
  await expect(page.getByText("server.settings.updated")).toBeVisible();

  await page.getByRole("combobox", { name: "Filter audit events by outcome" }).click();
  await page.getByRole("option", { name: "Failed" }).click();
  await expect(page.getByText("No audited operations matched the selected filters.")).toBeVisible();

  // 3. SQL Workbench: switch Query session mode to dedicated query role and verify executed role
  await page.getByRole("link", { name: "SQL Workbench", exact: true }).click();
  await expect(page).toHaveURL(/\/sql$/);

  await page.getByRole("combobox", { name: "Query session mode" }).click();
  await page.getByRole("option", { name: new RegExp(pg.queryUsername) }).click();
  await page.getByRole("textbox", { name: "SQL query editor" }).fill("SELECT current_user::text AS active_role;");
  await page.getByRole("button", { name: "Run read-only query" }).click();
  await expect(page.getByText(`role: ${pg.queryUsername}`)).toBeVisible();
  await expect(page.getByRole("cell", { name: pg.queryUsername, exact: true })).toBeVisible();
});

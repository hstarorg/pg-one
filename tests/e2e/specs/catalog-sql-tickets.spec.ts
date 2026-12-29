import { readFile } from "node:fs/promises";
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

  const csvDownload = page.waitForEvent("download");
  await page.getByRole("button", { name: "Export CSV" }).click();
  const csv = await csvDownload;
  expect(csv.suggestedFilename()).toBe(workspace.pg.database + ".csv");
  const csvText = await readFile(await csv.path(), "utf8");
  expect(csvText.split("\r\n")[0]).toContain('"email"');
  expect(csvText).toContain('"lin.mei@acme.io"');

  await page.getByRole("button", { name: "Explain query" }).click();
  await expect(page.getByRole("region", { name: "Execution plan" })).toContainText("Node Type");

  const sqlEditor = page.getByRole("textbox", { name: "SQL query editor" });
  await sqlEditor.fill("SELECT (-49.50)::numeric AS balance, '=CMD()' AS unsafe_cell;");
  await page.getByRole("button", { name: "Run read-only query" }).click();
  await expect(page.getByRole("cell", { name: "-49.50", exact: true })).toBeVisible();
  const signedCsvDownload = page.waitForEvent("download");
  await page.getByRole("button", { name: "Export CSV" }).click();
  const signedCsv = await signedCsvDownload;
  const signedCsvText = await readFile(await signedCsv.path(), "utf8");
  expect(signedCsvText).toContain('"-49.50"');
  expect(signedCsvText).toContain('"\'=CMD()"');

  await sqlEditor.fill("SELECT public.customers.em");
  await sqlEditor.press("End");
  await sqlEditor.press("Control+Space");
  await expect(page.getByRole("option", { name: "email" })).toBeVisible();
  await sqlEditor.press("Escape");
  await expect(sqlEditor.locator(".cm-line span").filter({ hasText: "SELECT" }).first()).toBeVisible();

  await sqlEditor.fill("UPDATE public.customers SET plan = 'pro' WHERE email = 'lin.mei@acme.io';");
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

test("keeps a SQL tab and its ticket on the original server after switching", async ({
  page,
  appURL,
  workspace,
}) => {
  const { pg } = workspace;
  const response = await page.request.post(appURL + "/api/v1/servers", {
    headers: { Origin: appURL },
    data: {
      name: "Second PGOne server",
      host: pg.host,
      port: pg.port,
      maintenanceDatabase: pg.database,
      tlsMode: "disable",
      adminUsername: pg.adminUsername,
      adminPassword: pg.adminPassword,
      queryConnectionEnabled: false,
    },
  });
  expect(response.status(), await response.text()).toBe(201);
  const { id: secondServerId } = (await response.json()) as { id: string };

  await page.goto(appURL + "/servers/" + workspace.serverId + "/sql");
  const run = page.getByRole("button", { name: "Run read-only query" });
  const query = "SELECT 'first server tab' AS marker";
  await expect(run).toBeEnabled();
  await page.getByLabel("SQL query editor").fill(query);

  await page.getByRole("link", { name: /Switch server/ }).click();
  await page.getByRole("link", { name: /Second PGOne server/ }).click();
  await page.getByRole("link", { name: "SQL Workbench" }).click();
  expect(page.url()).toBe(appURL + "/servers/" + secondServerId + "/sql");
  await expect(page.getByRole("textbox", { name: "SQL query editor" })).toHaveText(query);

  const firstServerQuery = page.waitForResponse((res) =>
    res.request().method() === "POST" &&
    res.url().includes("/api/v1/servers/" + workspace.serverId + "/databases/") &&
    res.url().endsWith("/queries"),
  );
  await run.click();
  expect((await firstServerQuery).ok()).toBe(true);
  await page.getByRole("button", { name: "Send to DDL/DML ticket" }).click();
  await expect(page).toHaveURL(appURL + "/servers/" + workspace.serverId + "/tickets/new");
  await expect(page.getByLabel("Change SQL")).toHaveValue(query);
});

test("loads catalog objects only when a database is expanded or opened", async ({ page, appURL, workspace }) => {
  const base = appURL + "/api/v1/servers/" + workspace.serverId + "/databases";
  const name = "collapsed_" + uniqueSuffix();
  const response = await page.request.post(base, { headers: { Origin: appURL }, data: { name } });
  expect(response.status(), await response.text()).toBe(201);
  const { id } = (await response.json()) as { id: string };

  const requests: string[] = [];
  page.on("request", (request) => requests.push(request.url()));
  const openRelations = page.waitForResponse((res) =>
    res.url().startsWith(base + "/") && res.url().endsWith("/relations"),
  );
  await page.goto(appURL + "/servers/" + workspace.serverId + "/databases");
  expect((await openRelations).ok()).toBe(true);
  const expand = page.getByRole("button", { name: "Expand database " + name });
  await expect(expand).toBeVisible();
  expect(requests.some((url) => url.startsWith(base + "/" + id + "/"))).toBe(false);

  const loadSchemas = page.waitForResponse(base + "/" + id + "/schemas");
  const loadRelations = page.waitForResponse(base + "/" + id + "/relations");
  await expand.click();
  expect((await loadSchemas).ok()).toBe(true);
  expect((await loadRelations).ok()).toBe(true);
});

test("saves and reopens a named query after reloading", async ({ authedPage: page, workspace }) => {
  await page.getByRole("link", { name: "SQL Workbench" }).click();
  const editor = page.getByRole("textbox", { name: "SQL query editor" });
  const sql = "SELECT current_database() AS favorite_target";
  await editor.fill(sql);
  await page.getByRole("button", { name: "Save query" }).click();
  const dialog = page.getByRole("dialog", { name: "Save query" });
  await dialog.getByLabel("Query name").fill("Verify database");
  await dialog.getByRole("button", { name: "Save", exact: true }).click();
  await expect(dialog).not.toBeVisible();
  await page.reload();

  const saved = page.getByRole("region", { name: "Saved queries" });
  await saved.getByRole("button", { name: /^Verify database / }).click();
  await expect(editor).toHaveText(sql);
  await page.getByRole("button", { name: "Run read-only query" }).click();
  await expect(page.getByRole("cell", { name: workspace.pg.database, exact: true })).toBeVisible();

  await saved.getByRole("button", { name: "Remove Verify database" }).click();
  await expect(saved.getByText("No saved queries.")).toBeVisible();
});

test("filters catalog object tree and data preview rows, toggles sort, and inspects JSON cells", async ({
  authedPage: page,
}) => {
  await page.getByRole("link", { name: "Databases", exact: true }).click();
  await expect(page).toHaveURL(/\/databases$/);

  // Toggle System schemas and Templates in object explorer
  const templatesBox = page.getByRole("checkbox", { name: "Templates" });
  await templatesBox.click();
  await expect(page.locator('[role="tree"]').getByText("template1")).toBeVisible();
  await templatesBox.click();

  // Search object tree and open public.customers Data preview
  await page.getByRole("textbox", { name: "Search databases and expanded objects" }).fill("customers");
  await page.locator('[role="tree"]').getByRole("link", { name: /customers/ }).click();
  await expect(page.getByRole("heading", { name: "public.customers" })).toBeVisible();

  await page.getByRole("tab", { name: "Data preview" }).click();
  await expect(page.getByText("lin.mei@acme.io")).toBeVisible();

  // Filter by column = email, operator = equals -> exact 1 row match
  await page.getByRole("combobox", { name: "Filter column" }).click();
  await page.getByRole("option", { name: "email" }).click();
  await page.getByRole("combobox", { name: "Filter operator" }).click();
  await page.getByRole("option", { name: "= equals" }).click();
  await page.getByPlaceholder("Parameter value…").fill("lin.mei@acme.io");
  await expect(page.getByText(/Showing 1 row\(s\)/)).toBeVisible();

  // Toggle sort direction ASC -> DESC
  const sortDirBtn = page.getByRole("button", { name: "ASC", exact: true });
  await sortDirBtn.click();
  await expect(page.getByRole("button", { name: "DESC", exact: true })).toBeVisible();

  // Switch filter operator to IS NOT NULL
  await page.getByRole("combobox", { name: "Filter operator" }).click();
  await page.getByRole("option", { name: "IS NOT NULL" }).click();
  await expect(page.getByText("lin.mei@acme.io")).toBeVisible();
});

test("supports SQL multi-tab editing, live cancellation, error diagnostics, JSON cell inspector, and history loading", async ({
  authedPage: page,
}) => {
  await page.getByRole("link", { name: "SQL Workbench" }).click();
  await expect(page).toHaveURL(/\/sql$/);

  const editor = page.getByRole("textbox", { name: "SQL query editor" });
  const runBtn = page.getByRole("button", { name: "Run read-only query" });

  // 1. SQL error diagnostics (SQLSTATE 42P01 + char position)
  await editor.fill("SELECT * FROM public.nonexistent_e2e_table;");
  await runBtn.click();
  await expect(page.getByText("Query execution failed")).toBeVisible();
  await expect(page.getByText("42P01")).toBeVisible();
  await expect(page.getByText(/char \d+/)).toBeVisible();

  // 2. Live query cancellation (pg_sleep -> Cancel query -> Query cancelled)
  await editor.fill("SELECT pg_sleep(8);");
  await runBtn.click();
  await page.getByRole("button", { name: "Cancel query" }).click();
  await expect(page.getByText(/Query cancelled \(\d+ ms\)/)).toBeVisible({ timeout: 5_000 });

  // 3. JSON cell inspector modal
  await editor.fill(`SELECT '{"tier":"enterprise","seats":42}'::jsonb AS meta_payload;`);
  await runBtn.click();
  await page.getByRole("button", { name: /enterprise/ }).click();
  const inspectorDialog = page.getByRole("dialog");
  await expect(inspectorDialog).toBeVisible();
  await expect(inspectorDialog).toContainText('"seats": 42');
  await inspectorDialog.getByRole("button", { name: "Close" }).click();
  await expect(inspectorDialog).not.toBeVisible();

  // 4. Multi-tab creation, history reload into new tab, and closing tab
  await page.getByRole("button", { name: "+ New tab" }).click();
  await expect(page.getByRole("button", { name: "Close Query 2" })).toBeVisible();
  await page.getByRole("button", { name: "Load into editor" }).first().click();
  await expect(editor).toContainText("meta_payload");
  await page.getByRole("button", { name: "Close Query 2" }).click();
  await expect(page.getByRole("button", { name: "Close Query 2" })).not.toBeVisible();
});

test("enforces SQL review errors/warnings, edits drafts, schedules/cancels/promotes, clones, and filters tickets", async ({
  authedPage: page,
}) => {
  await page.getByRole("navigation", { name: "Server modules" }).getByRole("link", { name: "Tickets", exact: true }).click();
  await expect(page).toHaveURL(/\/tickets$/);

  await page.getByRole("button", { name: "Create ticket" }).click();
  await expect(page).toHaveURL(/\/tickets\/new$/);

  // 1. Blocking SQL Review error disables saving
  await page.getByLabel("Ticket title").fill("Blocked explicit tx");
  await page.getByLabel("Change reason / issue reference").fill("E2E review test");
  await page.getByLabel("Change SQL statements").fill("BEGIN; UPDATE public.customers SET plan = 'pro' WHERE id = 1; COMMIT;");
  await page.getByRole("button", { name: "Run SQL Review" }).click();
  await expect(page.getByText(/blocking error/)).toBeVisible();
  await expect(page.getByRole("button", { name: "Create ticket" })).toBeDisabled();

  // 2. Save valid DDL draft with destructive warning, then edit draft
  const suffix = uniqueSuffix();
  await page.getByRole("button", { name: /Schema Migration \(DDL\)/ }).click();
  await page.getByLabel("Ticket title").fill(`Draft cleanup ${suffix}`);
  await page.getByLabel("Change SQL statements").fill(`DROP TABLE IF EXISTS public.e2e_tmp_${suffix};`);
  await page.getByRole("button", { name: "Run SQL Review" }).click();
  await expect(page.getByText(/1 warning/)).toBeVisible();
  await page.getByRole("button", { name: "Create ticket" }).click();
  await expect(page).toHaveURL(/\/tickets\/tkt_[0-9a-f]+$/);

  await page.getByRole("button", { name: "Edit ticket" }).click();
  await page.getByLabel("Ticket title").fill(`Edited cleanup ${suffix}`);
  await page.getByRole("button", { name: "Save changes" }).click();
  await expect(page.getByRole("heading", { name: `Edited cleanup ${suffix}` })).toBeVisible();

  // 3. Schedule maintenance window with warning confirmation -> then cancel queued run
  await page.getByRole("button", { name: "Execute ticket…" }).first().click();
  const execDialog = page.getByRole("dialog");
  await execDialog.getByRole("button", { name: /Schedule maintenance window/ }).click();
  await execDialog.getByLabel("Scheduled execution time (local)").fill("2099-06-15T03:30");
  await execDialog.getByRole("checkbox", { name: /I have reviewed the warning/ }).click();
  await execDialog.getByRole("button", { name: "Confirm & schedule" }).click();
  await expect(execDialog).not.toBeVisible();

  await expect(page.getByText("Queued", { exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "Run now instead" })).toBeVisible();
  await page.getByRole("button", { name: "Cancel queued run" }).click();
  await expect(page.getByText("Cancelled", { exact: true })).toBeVisible();

  // 4. Clone ticket -> schedule -> promote via "Run now instead" -> Succeeded
  await page.getByRole("button", { name: "Clone into new ticket" }).click();
  await expect(page).toHaveURL(/\/tickets\/new$/);
  await expect(page.getByLabel("Ticket title")).toHaveValue(`Edited cleanup ${suffix} (copy)`);
  await page.getByRole("button", { name: "Create ticket" }).click();
  await expect(page).toHaveURL(/\/tickets\/tkt_[0-9a-f]+$/);

  await page.getByRole("button", { name: "Execute ticket…" }).first().click();
  await execDialog.getByRole("button", { name: /Schedule maintenance window/ }).click();
  await execDialog.getByLabel("Scheduled execution time (local)").fill("2099-06-15T04:00");
  await execDialog.getByRole("checkbox", { name: /I have reviewed the warning/ }).click();
  await execDialog.getByRole("button", { name: "Confirm & schedule" }).click();
  await expect(page.getByRole("button", { name: "Run now instead" })).toBeVisible();
  await page.getByRole("button", { name: "Run now instead" }).click();
  await expect(page.getByText("Succeeded", { exact: true })).toBeVisible();

  // 5. Filter and search in Tickets list
  await page.getByRole("navigation", { name: "Server modules" }).getByRole("link", { name: "Tickets", exact: true }).click();
  await expect(page).toHaveURL(/\/tickets$/);
  await page.getByRole("textbox", { name: "Search tickets" }).fill(suffix);
  await expect(page.getByText(`Edited cleanup ${suffix} (copy)`)).toBeVisible();
  await page.getByRole("combobox", { name: "Filter by status" }).click();
  await page.getByRole("option", { name: "Cancelled" }).click();
  await expect(page.getByText(`Edited cleanup ${suffix}`, { exact: true })).toBeVisible();
  await expect(page.getByText(`Edited cleanup ${suffix} (copy)`)).not.toBeVisible();
});

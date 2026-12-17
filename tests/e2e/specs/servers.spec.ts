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

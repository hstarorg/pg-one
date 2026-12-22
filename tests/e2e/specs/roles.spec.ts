import { expect, test, uniqueSuffix } from "../fixtures";

test("create LOGIN and NOLOGIN group roles, manage memberships, apply app_ro grant template, and redact password SQL", async ({
  authedPage: page,
}) => {
  const groupName = `readers_grp_${uniqueSuffix()}`;
  const roleName = `report_bot_${uniqueSuffix()}`;
  const secretPass = "ReportBot88!Secret";

  // 1. Navigate to Roles & Grants and create a NOLOGIN group role first
  await page.getByRole("link", { name: "Roles & Grants", exact: true }).click();
  await expect(page).toHaveURL(/\/roles$/);

  const createDialog = page.getByRole("dialog", { name: "Create PostgreSQL user role" });
  await page.getByRole("button", { name: "Create role", exact: true }).click();
  await expect(createDialog).toBeVisible();
  await createDialog.getByLabel("Role name").fill(groupName);
  await createDialog.getByRole("checkbox", { name: /Allow direct client login/ }).click();
  await expect(createDialog.getByLabel("Initial password")).not.toBeVisible();
  await createDialog.getByRole("button", { name: "Create role", exact: true }).click();
  await expect(createDialog).not.toBeVisible();
  await expect(page).toHaveURL(/\/roles\/\d+$/);
  await expect(page.getByRole("heading", { name: groupName })).toBeVisible();

  // 2. Create a SCRAM-SHA-256 LOGIN role and grant + revoke membership in the NOLOGIN group role
  await page.getByRole("button", { name: "Create role", exact: true }).click();
  await expect(createDialog).toBeVisible();
  await createDialog.getByLabel("Role name").fill(roleName);
  await createDialog.getByLabel("Initial password").fill(secretPass);
  await createDialog.getByRole("button", { name: "Create role", exact: true }).click();
  await expect(createDialog).not.toBeVisible();
  await expect(page).toHaveURL(/\/roles\/\d+$/);
  await expect(page.getByRole("heading", { name: roleName })).toBeVisible();

  await page.getByRole("combobox", { name: "Select group role" }).click();
  await page.getByRole("option", { name: new RegExp(`^${groupName}`) }).click();
  await page.getByRole("button", { name: "Add membership" }).click();
  await expect(page.getByText(`Added "${roleName}" to role "${groupName}".`)).toBeVisible();

  await page.getByRole("button", { name: `Revoke membership in ${groupName}` }).click();
  await expect(page.getByText(`Revoked "${groupName}" membership from "${roleName}".`)).toBeVisible();

  // 2. Apply app_ro template (granting CONNECT, USAGE, SELECT, default privileges, and bound search_path)
  await page.getByRole("button", { name: "Grant template" }).click();
  await page.getByRole("button", { name: /app_ro/ }).click();
  await page.getByRole("button", { name: "Execute grant manifest" }).click();
  await expect(page.getByText(/Applied app_ro template/)).toBeVisible();
  await expect(page.getByText(/app_ro · Read-Only Query/)).toBeVisible();
  await expect(page.getByText(/Auto-inherited future objects:/)).toBeVisible();
  await expect(page.getByText(/search_path=/).first()).toBeVisible();

  // 3. Verify all role mutations generated tagged `Role & Grant` tickets and password SQL is masked as '********'
  await page.getByRole("link", { name: "Tickets", exact: true }).click();
  await expect(page).toHaveURL(/\/tickets$/);
  await expect(page.getByText("Role & Grant").first()).toBeVisible();

  await page.getByRole("link", { name: new RegExp(`Create PostgreSQL role "${roleName}"`) }).click();
  await expect(page.getByText("PASSWORD '********'")).toBeVisible();
  await expect(page.locator("body")).not.toContainText(secretPass);
  await expect(page.locator("body")).not.toContainText("SCRAM-SHA-256$");
});

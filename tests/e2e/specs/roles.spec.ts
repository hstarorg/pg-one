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

  // 2. Create a SCRAM-SHA-256 LOGIN role (verify generate-random auto-reveal, show/hide toggle, and reset on toggle/reopen)
  await page.getByRole("button", { name: "Create role", exact: true }).click();
  await expect(createDialog).toBeVisible();
  await createDialog.getByLabel("Role name").fill(roleName);
  const initialPassInput = createDialog.getByLabel("Initial password");
  await expect(initialPassInput).toHaveAttribute("type", "password");
  await createDialog.getByRole("button", { name: "Generate & copy random" }).click();
  await expect(initialPassInput).toHaveAttribute("type", "text");
  expect((await initialPassInput.inputValue()).length).toBeGreaterThanOrEqual(16);
  await expect(createDialog.getByRole("button", { name: "Generated & copied!" })).toBeVisible();
  await createDialog.getByRole("button", { name: "Hide password" }).click();
  await expect(initialPassInput).toHaveAttribute("type", "password");
  await createDialog.getByRole("button", { name: "Show password" }).click();
  await expect(initialPassInput).toHaveAttribute("type", "text");

  // Unchecking/rechecking LOGIN and closing/reopening the dialog must reset visibility back to hidden
  const loginCheckbox = createDialog.getByRole("checkbox", { name: /Allow direct client login/ });
  await loginCheckbox.click();
  await expect(initialPassInput).not.toBeVisible();
  await loginCheckbox.click();
  await expect(initialPassInput).toHaveAttribute("type", "password");

  await createDialog.getByRole("button", { name: "Show password" }).click();
  await expect(initialPassInput).toHaveAttribute("type", "text");
  await createDialog.getByRole("button", { name: "Cancel" }).click();
  await expect(createDialog).not.toBeVisible();

  await page.getByRole("button", { name: "Create role", exact: true }).click();
  await expect(createDialog).toBeVisible();
  await expect(initialPassInput).toHaveAttribute("type", "password");
  await createDialog.getByLabel("Role name").fill(roleName);
  await initialPassInput.fill(secretPass);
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

test("toggles login, resets passwords, applies app_owner and app_rw templates, and revokes direct grants", async ({
  authedPage: page,
}) => {
  const suffix = uniqueSuffix();
  const ownerRole = `owner_e2e_${suffix}`;
  const rwRole = `rw_e2e_${suffix}`;
  const appSchema = `app_${suffix}`;

  await page.getByRole("link", { name: "Roles & Grants", exact: true }).click();
  await expect(page).toHaveURL(/\/roles$/);

  const createDialog = page.getByRole("dialog", { name: "Create PostgreSQL user role" });
  const createLoginRole = async (name: string) => {
    await page.getByRole("button", { name: "Create role", exact: true }).click();
    await expect(createDialog).toBeVisible();
    await createDialog.getByLabel("Role name").fill(name);
    await createDialog.getByLabel("Initial password").fill("InitialRole99!Pass");
    await createDialog.getByRole("button", { name: "Create role", exact: true }).click();
    await expect(createDialog).not.toBeVisible();
    await expect(page.getByRole("heading", { name })).toBeVisible();
  };

  // 1. Create owner role -> Disable/Enable login -> Generated & Custom password reset
  await createLoginRole(ownerRole);

  await page.getByRole("button", { name: "Disable login" }).click();
  await expect(page.getByText(new RegExp(`Disabled LOGIN on "${ownerRole}"`))).toBeVisible();
  await page.getByRole("button", { name: "Enable login" }).click();
  await expect(page.getByText(new RegExp(`Re-enabled LOGIN on "${ownerRole}"`))).toBeVisible();

  await page.getByRole("button", { name: "Reset password" }).click();
  const resetDialog = page.getByRole("dialog");
  await resetDialog.getByRole("button", { name: "Generate & reset password" }).click();
  await expect(resetDialog).not.toBeVisible();
  await expect(page.getByText(/Copy one-time generated secret now: pg1_/)).toBeVisible();

  await page.getByRole("button", { name: "Reset password" }).click();
  await resetDialog.getByLabel("New password (optional)").fill("CustomReset99!E2E");
  await resetDialog.getByRole("button", { name: "Set password" }).click();
  await expect(resetDialog).not.toBeVisible();
  await expect(page.getByText(new RegExp(`Updated password for "${ownerRole}" via SCRAM-SHA-256 verifier`))).toBeVisible();

  // 2. Apply app_owner template with "+ Create new app schema…"
  await page.getByRole("button", { name: "Grant template" }).click();
  const grantDialog = page.getByRole("dialog");
  await grantDialog.getByRole("button", { name: /app_owner/ }).click();
  await grantDialog.getByLabel("Target boundary (Schema vs Whole DB)").click();
  await page.getByRole("option", { name: "+ Create new app schema…" }).click();
  await grantDialog.getByLabel("New application schema name").fill(appSchema);
  await grantDialog.getByRole("button", { name: "Execute grant manifest" }).click();
  await expect(grantDialog).not.toBeVisible();
  await expect(page.getByText(new RegExp(`Applied app_owner template`))).toBeVisible();
  await expect(page.getByText("app_owner · Schema Owner")).toBeVisible();

  // 3. Create rw role -> apply app_rw template on appSchema -> revoke direct schema grant
  await createLoginRole(rwRole);
  await page.getByRole("button", { name: "Grant template" }).click();
  await grantDialog.getByRole("button", { name: /app_rw/ }).click();
  await grantDialog.getByLabel("Target boundary (Schema vs Whole DB)").click();
  await page.getByRole("option", { name: new RegExp(appSchema) }).click();
  await grantDialog.getByRole("button", { name: "Execute grant manifest" }).click();
  await expect(grantDialog).not.toBeVisible();
  await expect(page.getByText("app_rw · Read-Write Data")).toBeVisible();

  await page.getByRole("button", { name: "Revoke schema" }).first().click();
  await expect(page.getByText(/Revoked direct SCHEMA/)).toBeVisible();
});

import { expect, test } from "../fixtures";

test("administrator setup, session reload, password rotation, and dropdown sign-out", async ({
  page,
  appURL,
}) => {
  // 1. Uninitialized SQLite redirects root to /setup
  await page.goto(appURL);
  await expect(page).toHaveURL(/\/setup$/);
  await expect(page.getByText("At least 8 characters.")).toBeVisible();

  // 2. Setup administrator with 8-character password and auto-enter /servers
  await page.getByLabel("Username").fill("pgadmin");
  await page.getByLabel("Password").fill("pass8chr");
  await page.getByRole("button", { name: "Create account" }).click();
  await expect(page).toHaveURL(/\/servers$/);

  // 3. Full page reload preserves authenticated session via HttpOnly cookie
  await page.reload();
  await expect(page).toHaveURL(/\/servers$/);
  const accountMenu = page.getByRole("button", { name: "Account menu for pgadmin" });
  await expect(accountMenu).toBeVisible();

  // 4. Open Account settings from dropdown (Account page itself has no Sign out button)
  await accountMenu.click();
  await page.getByRole("menuitem", { name: "Account settings" }).click();
  await expect(page).toHaveURL(/\/account$/);
  await expect(page.getByRole("button", { name: /Sign out/i })).toHaveCount(0);

  // 5. Rotate password -> revokes session and redirects to /login
  await page.getByLabel("Current password").fill("pass8chr");
  await page.getByLabel("New password", { exact: true }).fill("next8pwd");
  await page.getByLabel("Confirm new password").fill("next8pwd");
  await page.getByRole("button", { name: "Update password" }).click();
  await expect(page).toHaveURL(/\/login$/);

  // 6. Sign in with new password and sign out from topbar dropdown
  await page.getByLabel("Username").fill("pgadmin");
  await page.getByLabel("Password").fill("next8pwd");
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page).toHaveURL(/\/servers$/);

  await accountMenu.click();
  await page.getByRole("menuitem", { name: "Sign out" }).click();
  await expect(page).toHaveURL(/\/login$/);
});

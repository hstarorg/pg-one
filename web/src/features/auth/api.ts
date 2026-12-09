import { request } from "../../shared/api/client";

export interface Session {
  initialized: boolean;
  authenticated: boolean;
  username?: string;
  expiresAt?: string;
}

interface Credentials {
  username: string;
  password: string;
}

export function getSession(signal: AbortSignal) {
  return request<Session>("/session", { signal });
}

export function setupAdministrator(credentials: Credentials & { setupToken: string }) {
  return request<Session>("/setup", { method: "POST", data: credentials });
}

export function signIn(credentials: Credentials) {
  return request<Session>("/session", { method: "POST", data: credentials });
}

export function signOut() {
  return request<void>("/session", { method: "DELETE" });
}

export function changePassword(currentPassword: string, newPassword: string) {
  return request<void>("/account/password", {
    method: "PUT",
    data: { currentPassword, newPassword },
  });
}

// TINY-CI OVERRIDE of @groot/shell/store/auth (in additional_exclusions of
// .groot/boilerplate-sync.json, so groot-go sync leaves it alone). Same
// public surface as groot's store so the vendored Layout, ProtectedRoute,
// query-client and useSignOut work unchanged, minus what tiny-ci does not
// have: emails, passkeys and multiple accounts. tiny-ci has one admin,
// signed in with a password (Go: srv/api_v1.go). The email/passkey shapes
// below exist only so groot's own sign-in pages (unused here) typecheck.
import { create } from "zustand";
import { ApiError, apiClient } from "@groot/shell/lib/api";
import { describeError } from "@groot/shell/lib/feedback";

/** The signed-in user (`GET /auth/me`): always the tiny-ci admin. */
export interface SessionUser {
  id: number;
  email: string;
  name: string | null;
  /** groot's admin-only pages; tiny-ci's API never sends it (no such pages). */
  isAdmin?: boolean;
}

export type AuthStatus =
  | { status: "unknown" }
  | { status: "signedOut" }
  | { status: "signedIn"; user: SessionUser };

interface AuthState {
  user: SessionUser | null;
  isAuthenticated: boolean;
  hasCheckedAuth: boolean;
  /** Bumped on every sign-in and sign-out (the query cache resets on it). */
  generation: number;
  /** Sign in with the admin password. groot's (email, password) form is
   *  accepted for type compatibility; the email is ignored. */
  login: (...args: [password: string] | [email: string, password: string]) => Promise<SessionUser>;
  /** First run: set the admin password and sign in. 403 once it is set. */
  setup: (values: string | { email?: string; password: string; name?: string }) => Promise<SessionUser>;
  /** tiny-ci has no passkeys: always rejects. */
  loginWithPasskey: () => Promise<SessionUser>;
  logout: () => Promise<void>;
  checkAuth: () => Promise<void>;
  clearAuth: () => void;
}

/** Sign-in failure wording: a 401 always means the password was wrong. */
export function loginErrorDescription(error: unknown, fallback: string): string {
  if (error instanceof ApiError && error.status === 401) return "Wrong password.";
  return describeError(error, fallback);
}

export function selectAuthStatus(state: Pick<AuthState, "user" | "hasCheckedAuth">): AuthStatus {
  if (state.user) return { status: "signedIn", user: state.user };
  return state.hasCheckedAuth ? { status: "signedOut" } : { status: "unknown" };
}

let generationChangedAt = 0;

export const useAuthStore = create<AuthState>((set, get) => {
  const change = (user: SessionUser | null) => {
    generationChangedAt = performance.now();
    set((s) => ({
      user,
      isAuthenticated: user !== null,
      hasCheckedAuth: true,
      generation: s.generation + 1,
    }));
  };
  const signIn = async (run: () => Promise<SessionUser>) => {
    const user = await run();
    change(user);
    return user;
  };

  return {
    user: null,
    isAuthenticated: false,
    hasCheckedAuth: false,
    generation: 0,

    login: (...args) =>
      signIn(async () => {
        const password = args.length === 2 ? args[1] : args[0];
        const { user } = await apiClient.post<{ user: SessionUser }>("/auth/login", { password });
        return user;
      }),

    setup: (values) =>
      signIn(async () => {
        const password = typeof values === "string" ? values : values.password;
        const { user } = await apiClient.post<{ user: SessionUser }>("/auth/setup", { password });
        return user;
      }),

    loginWithPasskey: () => Promise.reject(new Error("tiny-ci signs in with a password only.")),

    logout: async () => {
      try {
        await apiClient.post("/auth/logout");
      } catch {
        // The local session ends either way.
      }
      change(null);
    },

    checkAuth: async () => {
      const startedAt = get().generation;
      let user: SessionUser | null = null;
      try {
        user = await apiClient.get<SessionUser>("/auth/me");
      } catch {
        // No session cookie, or an expired one.
      }
      if (get().generation !== startedAt) return;
      change(user);
    },

    clearAuth: () => change(null),
  };
});

apiClient.onUnauthorized(({ sentAt }) => {
  if (useAuthStore.getState().user !== null && sentAt >= generationChangedAt) {
    useAuthStore.getState().clearAuth();
  }
});

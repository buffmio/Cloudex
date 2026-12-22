// Copyright 2026 buffmio
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  type ReactNode,
} from 'react';
import { ApiError, apiFetch, onUnauthorized } from './api';

export type UserRole = 'admin' | 'operator' | 'viewer';

export interface Principal {
  user_id: string;
  username: string;
  display_name: string;
  role: UserRole;
}

export interface AuthScope {
  all_accounts: boolean;
  account_ids: string[];
  vault_groups: string[];
  can_write: boolean;
  can_ssh: boolean;
}

export interface AuthStatusResponse {
  initialized: boolean;
}

export interface AuthMeResponse {
  user: Principal;
  scope: AuthScope;
}

export interface LoginPayload {
  username: string;
  password: string;
}

export interface SetupPayload {
  username: string;
  display_name?: string;
  password: string;
}

export interface AuthContextValue {
  user: Principal | null;
  scope: AuthScope | null;
  initialized: boolean;
  isLoading: boolean;
  login: (username: string, password: string) => Promise<Principal>;
  setup: (payload: SetupPayload) => Promise<Principal>;
  logout: () => Promise<void>;
  refresh: () => Promise<void>;
  hasRole: (...roles: UserRole[]) => boolean;
}

const AUTH_STATUS_KEY = ['auth', 'status'] as const;
const AUTH_ME_KEY = ['auth', 'me'] as const;

const AuthContext = createContext<AuthContextValue | null>(null);

async function fetchAuthStatus(): Promise<AuthStatusResponse> {
  return apiFetch<AuthStatusResponse>('/api/v1/auth/status', {
    skipUnauthorizedHandler: true,
  });
}

async function fetchAuthMe(): Promise<AuthMeResponse | null> {
  try {
    return await apiFetch<AuthMeResponse>('/api/v1/auth/me', {
      skipUnauthorizedHandler: true,
    });
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) {
      return null;
    }
    throw err;
  }
}

/**
 * Provides authenticated user state, initialization status, RBAC role helper,
 * and automatic 401 session invalidation across the Cloudex SPA.
 */
export function AuthProvider({ children }: { children: ReactNode }) {
  const queryClient = useQueryClient();

  const statusQuery = useQuery({
    queryKey: AUTH_STATUS_KEY,
    queryFn: fetchAuthStatus,
    staleTime: 30_000,
    retry: false,
  });

  const initialized = statusQuery.data?.initialized ?? false;

  const meQuery = useQuery({
    queryKey: AUTH_ME_KEY,
    queryFn: fetchAuthMe,
    enabled: initialized,
    staleTime: 60_000,
    retry: false,
  });

  useEffect(() => {
    return onUnauthorized(() => {
      queryClient.setQueryData<AuthMeResponse | null>(AUTH_ME_KEY, null);
    });
  }, [queryClient]);

  const refresh = useCallback(async () => {
    const status = await queryClient.fetchQuery({
      queryKey: AUTH_STATUS_KEY,
      queryFn: fetchAuthStatus,
      staleTime: 0,
    });
    if (status.initialized) {
      await queryClient.fetchQuery({
        queryKey: AUTH_ME_KEY,
        queryFn: fetchAuthMe,
        staleTime: 0,
      });
    } else {
      queryClient.setQueryData<AuthMeResponse | null>(AUTH_ME_KEY, null);
    }
  }, [queryClient]);

  const login = useCallback(
    async (username: string, password: string): Promise<Principal> => {
      const res = await apiFetch<{ user: Principal }>('/api/v1/auth/login', {
        method: 'POST',
        json: { username, password },
        skipUnauthorizedHandler: true,
      });
      queryClient.setQueryData<AuthStatusResponse>(AUTH_STATUS_KEY, { initialized: true });
      const me = await queryClient.fetchQuery({
        queryKey: AUTH_ME_KEY,
        queryFn: fetchAuthMe,
        staleTime: 0,
      });
      return me?.user ?? res.user;
    },
    [queryClient],
  );

  const setup = useCallback(
    async (payload: SetupPayload): Promise<Principal> => {
      const res = await apiFetch<{ user: Principal; initialized: boolean }>('/api/v1/auth/setup', {
        method: 'POST',
        json: payload,
        skipUnauthorizedHandler: true,
      });
      queryClient.setQueryData<AuthStatusResponse>(AUTH_STATUS_KEY, { initialized: true });
      const me = await queryClient.fetchQuery({
        queryKey: AUTH_ME_KEY,
        queryFn: fetchAuthMe,
        staleTime: 0,
      });
      return me?.user ?? res.user;
    },
    [queryClient],
  );

  const logout = useCallback(async () => {
    try {
      await apiFetch<{ logged_out: boolean }>('/api/v1/auth/logout', {
        method: 'POST',
        skipUnauthorizedHandler: true,
      });
    } finally {
      queryClient.setQueryData<AuthMeResponse | null>(AUTH_ME_KEY, null);
      queryClient.removeQueries({
        predicate: (query) =>
          query.queryKey[0] !== 'auth' && query.queryKey[0] !== 'capabilities',
      });
    }
  }, [queryClient]);

  const user = meQuery.data?.user ?? null;
  const scope = meQuery.data?.scope ?? null;

  const hasRole = useCallback(
    (...roles: UserRole[]) => Boolean(user && roles.includes(user.role)),
    [user],
  );

  const isLoading = statusQuery.isLoading || (initialized && meQuery.isLoading);

  const value = useMemo<AuthContextValue>(
    () => ({
      user,
      scope,
      initialized,
      isLoading,
      login,
      setup,
      logout,
      refresh,
      hasRole,
    }),
    [user, scope, initialized, isLoading, login, setup, logout, refresh, hasRole],
  );

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

/** Hook returning the current authentication state and actions. Must be inside `AuthProvider`. */
export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext);
  if (!ctx) {
    throw new Error('useAuth must be used within an AuthProvider');
  }
  return ctx;
}

/** Optional auth hook for layout shells that can also receive explicit props in tests. */
export function useOptionalAuth(): AuthContextValue | null {
  return useContext(AuthContext);
}

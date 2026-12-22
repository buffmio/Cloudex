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

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { Loader2 } from 'lucide-react';
import { lazy, Suspense, type ReactNode } from 'react';
import { BrowserRouter, Navigate, Route, Routes, useLocation } from 'react-router-dom';
import { ConsoleShell } from './components/layout/ConsoleShell';
import { ApiError } from './lib/api';
import { AuthProvider, useAuth } from './lib/auth';
import { DashboardPage } from './pages/DashboardPage';
import { InstancesPage } from './pages/InstancesPage';
import { LoginSetupPage } from './pages/LoginSetupPage';

const AccountsRbacPage = lazy(() =>
  import('./pages/AccountsRbacPage').then((m) => ({ default: m.AccountsRbacPage })),
);
const CreateVmWizardPage = lazy(() =>
  import('./pages/CreateVmWizardPage').then((m) => ({ default: m.CreateVmWizardPage })),
);
const DisksPage = lazy(() => import('./pages/DisksPage').then((m) => ({ default: m.DisksPage })));
const InstanceDetailPage = lazy(() =>
  import('./pages/InstanceDetailPage').then((m) => ({ default: m.InstanceDetailPage })),
);
const NetworkPage = lazy(() =>
  import('./pages/NetworkPage').then((m) => ({ default: m.NetworkPage })),
);
const SecurityGroupsPage = lazy(() =>
  import('./pages/SecurityGroupsPage').then((m) => ({ default: m.SecurityGroupsPage })),
);
const SnapshotsImagesPage = lazy(() =>
  import('./pages/SnapshotsImagesPage').then((m) => ({ default: m.SnapshotsImagesPage })),
);
const VaultAuditPage = lazy(() =>
  import('./pages/VaultAuditPage').then((m) => ({ default: m.VaultAuditPage })),
);
const WebSshPage = lazy(() =>
  import('./pages/WebSshPage').then((m) => ({ default: m.WebSshPage })),
);

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      retry: (failureCount, error) => {
        if (error instanceof ApiError && error.status >= 400 && error.status < 500) {
          return false;
        }
        return failureCount < 1;
      },
      refetchOnWindowFocus: false,
    },
    mutations: {
      retry: false,
    },
  },
});

function RequireAuth({ children }: { children: ReactNode }) {
  const { user, isLoading } = useAuth();
  const location = useLocation();

  if (isLoading) {
    return (
      <div
        role="status"
        className="min-h-screen-dvh flex items-center justify-center gap-2 bg-[var(--color-ground)] text-[var(--color-ink-muted)] text-[13px]"
      >
        <Loader2 size={16} strokeWidth={1.5} className="animate-spin shrink-0" aria-hidden="true" />
        <span>加载中…</span>
      </div>
    );
  }

  if (!user) {
    return <Navigate to="/login" replace state={{ from: location }} />;
  }

  return <>{children}</>;
}

function RequireAdmin({ children }: { children: ReactNode }) {
  const { hasRole } = useAuth();
  if (!hasRole('admin')) {
    return <Navigate to="/" replace />;
  }
  return <>{children}</>;
}

function RequireWriter({ children }: { children: ReactNode }) {
  const { hasRole } = useAuth();
  if (!hasRole('admin', 'operator')) {
    return <Navigate to="/instances" replace />;
  }
  return <>{children}</>;
}

function RouteFallback() {
  return (
    <div
      role="status"
      className="min-h-screen-dvh flex items-center justify-center gap-2 bg-[var(--color-ground)] text-[var(--color-ink-muted)] text-[13px]"
    >
      <Loader2 size={16} strokeWidth={1.5} className="animate-spin shrink-0" aria-hidden="true" />
      <span>加载中…</span>
    </div>
  );
}

export function AppRoutes() {
  return (
    <Suspense fallback={<RouteFallback />}>
      <Routes>
      <Route path="/login" element={<LoginSetupPage />} />
      <Route
        element={
          <RequireAuth>
            <ConsoleShell />
          </RequireAuth>
        }
      >
        <Route path="/" element={<DashboardPage />} />
        <Route path="/instances" element={<InstancesPage />} />
        <Route path="/instances/new" element={<Navigate to="/instances/create" replace />} />
        <Route
          path="/instances/create"
          element={
            <RequireWriter>
              <CreateVmWizardPage />
            </RequireWriter>
          }
        />
        <Route path="/instances/:id" element={<InstanceDetailPage />} />
        <Route path="/ssh" element={<WebSshPage />} />
        <Route path="/disks" element={<DisksPage />} />
        <Route path="/security-groups" element={<SecurityGroupsPage />} />
        <Route path="/network" element={<NetworkPage />} />
        <Route path="/snapshots" element={<SnapshotsImagesPage />} />
        <Route
          path="/accounts"
          element={
            <RequireAdmin>
              <AccountsRbacPage section="accounts" />
            </RequireAdmin>
          }
        />
        <Route
          path="/members"
          element={
            <RequireAdmin>
              <AccountsRbacPage section="members" />
            </RequireAdmin>
          }
        />
        <Route
          path="/vault"
          element={
            <RequireAdmin>
              <VaultAuditPage section="vault" />
            </RequireAdmin>
          }
        />
        <Route
          path="/audit-logs"
          element={
            <RequireAdmin>
              <VaultAuditPage section="audit" />
            </RequireAdmin>
          }
        />
        <Route path="*" element={<Navigate to="/" replace />} />
      </Route>
      </Routes>
    </Suspense>
  );
}

export default function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <BrowserRouter>
        <AuthProvider>
          <AppRoutes />
        </AuthProvider>
      </BrowserRouter>
    </QueryClientProvider>
  );
}

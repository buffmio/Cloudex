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

package api

import (
	"context"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/oswald/cloudex/internal/auth"
	"github.com/oswald/cloudex/internal/cloud"
)

// RouterDeps provides modular optional dependencies for constructing the Cloudex HTTP router.
// Optional route groups and extension hooks allow downstream feature handlers and SPA static
// serving to mount without breaking earlier handler suites.
type RouterDeps struct {
	AuthMiddleware       *auth.Middleware
	AuthHandler          *AuthHandler
	AccountHandler       *AccountHandler
	UserHandler          *UserHandler
	VMHandler            *VMHandler
	MonitorHandler       *MonitorHandler
	ResourceHandler      *ResourceHandler
	MetadataHandler      *MetadataHandler
	VaultHandler         *VaultHandler
	SSHHandler           *SSHHandler
	HealthCheck          func(ctx context.Context) error
	PublicRoutes         func(r chi.Router)
	ProtectedRoutes      func(r chi.Router)
	SPAFallback          http.Handler
}

// NewRouter constructs the Chi v5 HTTP router for Cloudex APIs and optional SPA fallback.
func NewRouter(deps RouterDeps) http.Handler {
	r := chi.NewRouter()
	r.Use(jsonRecoverer)

	// Health probe (plain JSON status object without envelope).
	r.Get("/healthz", func(w http.ResponseWriter, req *http.Request) {
		if deps.HealthCheck != nil {
			if err := deps.HealthCheck(req.Context()); err != nil {
				WriteRawJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "error"})
				return
			}
		}
		WriteRawJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// Public API endpoints.
	r.Route("/api/v1", func(v1 chi.Router) {
		v1.Get("/capabilities", func(w http.ResponseWriter, _ *http.Request) {
			WriteJSON(w, http.StatusOK, cloud.CapabilityMatrix())
		})

		if deps.AuthHandler != nil {
			v1.Get("/auth/status", deps.AuthHandler.Status)
			v1.Post("/auth/setup", deps.AuthHandler.Setup)
			v1.Post("/auth/login", deps.AuthHandler.Login)
			v1.Post("/auth/logout", deps.AuthHandler.Logout)
		}

		if deps.PublicRoutes != nil {
			deps.PublicRoutes(v1)
		}

		// Protected API endpoints (require valid session JWT).
		v1.Group(func(authed chi.Router) {
			authed.Use(requireAuthMiddleware(deps.AuthMiddleware))

			if deps.AuthHandler != nil {
				authed.Get("/auth/me", deps.AuthHandler.Me)
			}

			if deps.AccountHandler != nil {
				// Read endpoints scoped by Authorizer.
				authed.Get("/accounts", deps.AccountHandler.List)
				authed.Get("/accounts/{id}", deps.AccountHandler.Get)
				authed.Get("/accounts/{id}/regions", deps.AccountHandler.ListRegions)
				authed.Get("/sync-tasks", deps.AccountHandler.ListSyncTasks)
				authed.Get("/dashboard/summary", deps.AccountHandler.DashboardSummary)

				// Admin-only account & region configuration endpoints.
				authed.Group(func(admin chi.Router) {
					admin.Use(requireRoleMiddleware(deps.AuthMiddleware, auth.RoleAdmin))
					admin.Post("/accounts", deps.AccountHandler.Create)
					admin.Post("/accounts/test-connection", deps.AccountHandler.TestConnection)
					admin.Post("/accounts/discover-azure-subscriptions", deps.AccountHandler.DiscoverAzureSubscriptions)
					admin.Patch("/accounts/{id}", deps.AccountHandler.Update)
					admin.Delete("/accounts/{id}", deps.AccountHandler.Delete)
					admin.Put("/accounts/{id}/regions", deps.AccountHandler.UpdateRegions)
					admin.Post("/accounts/{id}/probe-active-regions", deps.AccountHandler.ProbeActiveRegions)
				})

				// Operator + Admin sync execution & cancellation (Viewer blocked with 403).
				authed.Group(func(writer chi.Router) {
					writer.Use(requireRoleMiddleware(deps.AuthMiddleware, auth.RoleAdmin, auth.RoleOperator))
					writer.Post("/accounts/{id}/sync", deps.AccountHandler.Sync)
					writer.Post("/sync-tasks/{id}/cancel", deps.AccountHandler.CancelSyncTask)
				})
			}

			if deps.UserHandler != nil {
				authed.Group(func(admin chi.Router) {
					admin.Use(requireRoleMiddleware(deps.AuthMiddleware, auth.RoleAdmin))
					admin.Get("/users", deps.UserHandler.List)
					admin.Post("/users", deps.UserHandler.Create)
					admin.Patch("/users/{id}", deps.UserHandler.Update)
					admin.Delete("/users/{id}", deps.UserHandler.Delete)
					admin.Get("/users/{id}/grants", deps.UserHandler.GetGrants)
					admin.Put("/users/{id}/grants", deps.UserHandler.UpdateGrants)
				})
			}

			if deps.VMHandler != nil {
				// Scoped read endpoints (Admin / granted Operator / granted Viewer).
				authed.Get("/vms", deps.VMHandler.List)
				authed.Get("/vms/{id}", deps.VMHandler.Get)
				authed.Get("/operations", deps.VMHandler.ListOperations)
				authed.Get("/operations/{id}", deps.VMHandler.GetOperation)

				// Write endpoints (Admin + granted Operator; Viewer blocked with 403).
				authed.Group(func(writer chi.Router) {
					writer.Use(requireRoleMiddleware(deps.AuthMiddleware, auth.RoleAdmin, auth.RoleOperator))
					writer.Post("/vms", deps.VMHandler.Create)
					writer.Post("/vms/batch", deps.VMHandler.Batch)
					writer.Post("/vms/{id}/start", deps.VMHandler.Start)
					writer.Post("/vms/{id}/stop", deps.VMHandler.Stop)
					writer.Post("/vms/{id}/reboot", deps.VMHandler.Reboot)
					writer.Post("/vms/{id}/change-config", deps.VMHandler.ChangeConfig)
					writer.Post("/vms/{id}/rebuild-root", deps.VMHandler.RebuildRoot)
					writer.Post("/vms/{id}/deploy", deps.VMHandler.Deploy)
					writer.Patch("/vms/{id}/name", deps.VMHandler.UpdateName)
					writer.Put("/vms/{id}/tags", deps.VMHandler.SetTags)
					writer.Post("/vms/{id}/save-image", deps.VMHandler.SaveImage)
					writer.Delete("/vms/{id}", deps.VMHandler.Delete)
				})
			}

			if deps.MonitorHandler != nil {
				// Read-only on-demand metrics (Admin / granted Operator / granted Viewer).
				authed.Get("/vms/{id}/metrics", deps.MonitorHandler.GetVMMetrics)
			}

			if deps.ResourceHandler != nil {
				// Scoped read endpoints (Admin / granted Operator / granted Viewer).
				authed.Get("/disks", deps.ResourceHandler.ListDisks)
				authed.Get("/security-groups", deps.ResourceHandler.ListSecurityGroups)
				authed.Get("/security-groups/{id}", deps.ResourceHandler.GetSecurityGroup)
				authed.Get("/eips", deps.ResourceHandler.ListEIPs)
				authed.Get("/snapshots", deps.ResourceHandler.ListSnapshots)
				authed.Get("/images", deps.ResourceHandler.ListImages)
				authed.Get("/vpcs", deps.ResourceHandler.ListVPCs)

				// Write endpoints (Admin + granted Operator; Viewer blocked with 403).
				authed.Group(func(writer chi.Router) {
					writer.Use(requireRoleMiddleware(deps.AuthMiddleware, auth.RoleAdmin, auth.RoleOperator))
					writer.Post("/disks", deps.ResourceHandler.CreateDisk)
					writer.Post("/disks/{id}/attach", deps.ResourceHandler.AttachDisk)
					writer.Post("/disks/{id}/detach", deps.ResourceHandler.DetachDisk)
					writer.Post("/disks/{id}/resize", deps.ResourceHandler.ResizeDisk)
					writer.Delete("/disks/{id}", deps.ResourceHandler.DeleteDisk)

					writer.Put("/security-groups/{id}/rules", deps.ResourceHandler.UpdateSecurityGroupRules)
					writer.Put("/vms/{id}/security-groups", deps.ResourceHandler.SetVMSecurityGroups)

					writer.Post("/vms/{id}/replace-public-ip", deps.ResourceHandler.ReplaceVMPublicIP)
					writer.Post("/eips", deps.ResourceHandler.AllocateEIP)
					writer.Post("/eips/{id}/associate", deps.ResourceHandler.AssociateEIP)
					writer.Post("/eips/{id}/dissociate", deps.ResourceHandler.DissociateEIP)
					writer.Delete("/eips/{id}", deps.ResourceHandler.ReleaseEIP)

					writer.Post("/snapshots", deps.ResourceHandler.CreateSnapshot)
					writer.Delete("/snapshots/{id}", deps.ResourceHandler.DeleteSnapshot)

					writer.Delete("/images/{id}", deps.ResourceHandler.DeleteImage)
				})
			}

			if deps.MetadataHandler != nil {
				authed.Get("/metadata/skus", deps.MetadataHandler.ListSkus)
				authed.Get("/metadata/public-images", deps.MetadataHandler.ListPublicImages)
				authed.Get("/metadata/pricing", deps.MetadataHandler.GetPricing)
			}

			if deps.VaultHandler != nil {
				// Admin + Operator read paths (Viewer blocked with 403; Operator scoped to global + inherited groups).
				authed.Group(func(writer chi.Router) {
					writer.Use(requireRoleMiddleware(deps.AuthMiddleware, auth.RoleAdmin, auth.RoleOperator))
					writer.Get("/ssh-credentials", deps.VaultHandler.ListSSHCredentials)
					writer.Get("/bastions", deps.VaultHandler.ListBastions)
				})

				// Admin-only SSH credential vault, bastion management, and audit logs.
				authed.Group(func(admin chi.Router) {
					admin.Use(requireRoleMiddleware(deps.AuthMiddleware, auth.RoleAdmin))
					admin.Post("/ssh-credentials", deps.VaultHandler.CreateSSHCredential)
					admin.Patch("/ssh-credentials/{id}", deps.VaultHandler.UpdateSSHCredential)
					admin.Delete("/ssh-credentials/{id}", deps.VaultHandler.DeleteSSHCredential)

					admin.Post("/bastions", deps.VaultHandler.CreateBastion)
					admin.Patch("/bastions/{id}", deps.VaultHandler.UpdateBastion)
					admin.Delete("/bastions/{id}", deps.VaultHandler.DeleteBastion)

					admin.Get("/audit-logs", deps.VaultHandler.ListAuditLogs)
				})
			}

			if deps.SSHHandler != nil {
				// Admin + authorized Operator Web SSH proxy and VM host key trust.
				authed.Group(func(writer chi.Router) {
					writer.Use(requireRoleMiddleware(deps.AuthMiddleware, auth.RoleAdmin, auth.RoleOperator))
					writer.Get("/vms/{id}/ssh/ws", deps.SSHHandler.ConnectWS)
					writer.Post("/vms/{id}/ssh/trust-host-key", deps.SSHHandler.TrustVMHostKey)
				})

				// Admin-only bastion TOFU host key trust/replacement.
				authed.Group(func(admin chi.Router) {
					admin.Use(requireRoleMiddleware(deps.AuthMiddleware, auth.RoleAdmin))
					admin.Post("/bastions/{id}/trust-host-key", deps.SSHHandler.TrustBastionHostKey)
				})
			}

			if deps.ProtectedRoutes != nil {
				deps.ProtectedRoutes(authed)
			}
		})
	})

	// Never fall back /api/* to SPA HTML.
	r.MethodNotAllowed(func(w http.ResponseWriter, req *http.Request) {
		if isAPIPath(req.URL.Path) || deps.SPAFallback == nil {
			WriteError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed", nil)
			return
		}
		deps.SPAFallback.ServeHTTP(w, req)
	})

	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		if isAPIPath(req.URL.Path) || deps.SPAFallback == nil {
			WriteError(w, http.StatusNotFound, "NOT_FOUND", "endpoint not found", nil)
			return
		}
		deps.SPAFallback.ServeHTTP(w, req)
	})

	return r
}

func isAPIPath(p string) bool {
	return p == "/api" || strings.HasPrefix(p, "/api/")
}

func requireAuthMiddleware(mw *auth.Middleware) func(http.Handler) http.Handler {
	if mw != nil {
		return mw.RequireAuth
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := auth.PrincipalFromContext(r.Context()); !ok {
				WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func requireRoleMiddleware(mw *auth.Middleware, roles ...auth.Role) func(http.Handler) http.Handler {
	if mw != nil {
		return mw.RequireRole(roles...)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := auth.PrincipalFromContext(r.Context())
			if !ok {
				WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
				return
			}
			if !slices.Contains(roles, p.Role) {
				WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions", nil)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func jsonRecoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("http handler panic recovered",
					"method", r.Method,
					"path", r.URL.Path,
					"panic", rec,
					"stack", string(debug.Stack()),
				)
				WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "unexpected internal server error", nil)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

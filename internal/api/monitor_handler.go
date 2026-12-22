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
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/oswald/cloudex/internal/auth"
	"github.com/oswald/cloudex/internal/crypto"
	"github.com/oswald/cloudex/internal/monitor"
)

// MonitorStore abstracts VM and cloud account lookup needed for on-demand VM metrics.
type MonitorStore interface {
	GetVM(ctx context.Context, id uuid.UUID) (VMRecord, bool, error)
	GetAccount(ctx context.Context, id uuid.UUID) (AccountRecord, bool, error)
}

var _ MonitorStore = (*PGVMStore)(nil)

// MonitorHandler exposes on-demand cloud-native VM performance monitoring APIs.
type MonitorHandler struct {
	store      MonitorStore
	cipher     *crypto.Cipher
	service    *monitor.Service
	authorizer *auth.Authorizer
}

// NewMonitorHandler constructs a MonitorHandler.
func NewMonitorHandler(
	store MonitorStore,
	cipher *crypto.Cipher,
	service *monitor.Service,
	authorizer *auth.Authorizer,
) *MonitorHandler {
	return &MonitorHandler{
		store:      store,
		cipher:     cipher,
		service:    service,
		authorizer: authorizer,
	}
}

type vmMetricsHTTPResponse struct {
	VMID uuid.UUID `json:"vm_id"`
	monitor.VMMetricsResponse
}

// GetVMMetrics handles GET /api/v1/vms/{id}/metrics?window=1h|6h|24h|7d.
// Admin, granted Operator, and granted Viewer roles may all read metrics.
func (h *MonitorHandler) GetVMMetrics(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil || h.service == nil || h.authorizer == nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "monitor service unavailable", nil)
		return
	}
	principal, ok := auth.PrincipalFromContext(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
		return
	}
	vmID, err := parseUUIDParam(r, "id")
	if err != nil {
		WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid vm id", nil)
		return
	}

	q := r.URL.Query()
	window := "1h"
	if q.Has("window") {
		window = strings.TrimSpace(q.Get("window"))
	}
	if !monitor.IsValidWindow(window) {
		WriteError(w, http.StatusBadRequest, "INVALID_WINDOW", "window must be one of 1h, 6h, 24h, 7d", nil)
		return
	}

	vm, found, err := h.store.GetVM(r.Context(), vmID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load vm", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "VM_NOT_FOUND", "vm not found", nil)
		return
	}

	allowed, err := h.authorizer.CanAccessAccount(r.Context(), principal, vm.AccountID, false)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to evaluate permissions", nil)
		return
	}
	if !allowed {
		WriteError(w, http.StatusForbidden, "FORBIDDEN", "insufficient permissions for this vm", nil)
		return
	}

	acc, found, err := h.store.GetAccount(r.Context(), vm.AccountID)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load cloud account", nil)
		return
	}
	if !found {
		WriteError(w, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "cloud account not found", nil)
		return
	}

	spec, err := decryptAccountSpec(h.cipher, acc)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to decrypt cloud account credentials", nil)
		return
	}
	secrets := collectSecretsFromSpec(spec)

	resp, err := h.service.QueryVMMetricsWithOS(r.Context(), spec, vm.RegionID, vm.ExternalID, vm.OSType, window)
	if err != nil {
		switch {
		case errors.Is(err, monitor.ErrInvalidWindow):
			WriteError(w, http.StatusBadRequest, "INVALID_WINDOW", err.Error(), nil)
		case errors.Is(err, monitor.ErrInvalidQuery):
			WriteError(w, http.StatusBadRequest, "VALIDATION_ERROR", redactSecrets(err.Error(), secrets...), nil)
		case r.Context().Err() != nil && errors.Is(err, context.Canceled):
			WriteError(w, http.StatusRequestTimeout, "REQUEST_CANCELED", "metrics request canceled", nil)
		default:
			writeMappedResourceCloudError(w, "VM_NOT_FOUND", err, secrets...)
		}
		return
	}

	if resp.Cached {
		w.Header().Set("X-Cache", "HIT")
	} else {
		w.Header().Set("X-Cache", "MISS")
	}
	WriteJSON(w, http.StatusOK, vmMetricsHTTPResponse{
		VMID:              vm.ID,
		VMMetricsResponse: resp,
	})
}

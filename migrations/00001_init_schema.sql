-- Copyright 2026 buffmio
--
-- Licensed under the Apache License, Version 2.0 (the "License");
-- you may not use this file except in compliance with the License.
-- You may obtain a copy of the License at
--
--     http://www.apache.org/licenses/LICENSE-2.0
--
-- Unless required by applicable law or agreed to in writing, software
-- distributed under the License is distributed on an "AS IS" BASIS,
-- WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
-- See the License for the specific language governing permissions and
-- limitations under the License.

-- +goose Up
-- 1. users
CREATE TABLE users (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    username TEXT NOT NULL UNIQUE,
    display_name TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL CHECK (role IN ('admin', 'operator', 'viewer')),
    password_hash TEXT NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT true,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- 2. cloud_accounts (created before user_grants & resource tables due to FKs)
CREATE TABLE cloud_accounts (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name TEXT NOT NULL,
    provider TEXT NOT NULL CHECK (provider IN ('aws', 'azure', 'google')),
    cloud_env TEXT NOT NULL DEFAULT '',
    credentials_enc BYTEA NOT NULL,
    credential_hint TEXT NOT NULL DEFAULT '',
    proxy_url TEXT NOT NULL DEFAULT '',
    group_name TEXT NOT NULL DEFAULT '',
    sync_interval_minutes INT NOT NULL DEFAULT 5,
    health_status TEXT NOT NULL DEFAULT 'unknown',
    last_sync_at TIMESTAMPTZ,
    last_error TEXT NOT NULL DEFAULT '',
    backoff_until TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_cloud_accounts_group_name ON cloud_accounts (group_name);
CREATE INDEX idx_cloud_accounts_provider ON cloud_accounts (provider);

-- 3. user_grants
CREATE TABLE user_grants (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    account_id UUID REFERENCES cloud_accounts(id) ON DELETE CASCADE,
    group_name TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK ((account_id IS NOT NULL) <> (group_name IS NOT NULL)),
    CHECK (group_name IS NULL OR group_name <> '')
);

CREATE INDEX idx_user_grants_user_id ON user_grants (user_id);
CREATE UNIQUE INDEX idx_user_grants_user_account ON user_grants (user_id, account_id) WHERE account_id IS NOT NULL;
CREATE UNIQUE INDEX idx_user_grants_user_group ON user_grants (user_id, group_name) WHERE group_name IS NOT NULL;

-- 4. audit_logs
CREATE TABLE audit_logs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID REFERENCES users(id) ON DELETE SET NULL,
    username TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL DEFAULT '',
    source_ip TEXT NOT NULL DEFAULT '',
    action TEXT NOT NULL,
    target_type TEXT NOT NULL DEFAULT '',
    target_id TEXT NOT NULL DEFAULT '',
    params_summary JSONB NOT NULL DEFAULT '{}'::jsonb,
    status TEXT NOT NULL,
    error_message TEXT NOT NULL DEFAULT '',
    duration_ms INT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_audit_logs_created_at ON audit_logs (created_at DESC);
CREATE INDEX idx_audit_logs_user_created ON audit_logs (user_id, created_at DESC);
CREATE INDEX idx_audit_logs_action_created ON audit_logs (action, created_at DESC);

-- 5. cloud_account_regions
CREATE TABLE cloud_account_regions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID NOT NULL REFERENCES cloud_accounts(id) ON DELETE CASCADE,
    region_id TEXT NOT NULL,
    region_name TEXT NOT NULL DEFAULT '',
    enabled BOOLEAN NOT NULL DEFAULT false,
    last_sync_at TIMESTAMPTZ,
    vm_count INT NOT NULL DEFAULT 0,
    UNIQUE (account_id, region_id)
);

CREATE INDEX idx_cloud_account_regions_enabled ON cloud_account_regions (account_id, enabled);

-- 6. ssh_credentials
CREATE TABLE ssh_credentials (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name TEXT NOT NULL,
    username TEXT NOT NULL,
    auth_type TEXT NOT NULL CHECK (auth_type IN ('key', 'password')),
    secret_enc BYTEA NOT NULL,
    passphrase_enc BYTEA,
    scope TEXT NOT NULL CHECK (scope IN ('global', 'group')),
    group_name TEXT NOT NULL DEFAULT '',
    created_by UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_ssh_credentials_scope_group ON ssh_credentials (scope, group_name);

-- 7. bastions
CREATE TABLE bastions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name TEXT NOT NULL,
    host TEXT NOT NULL,
    port INT NOT NULL DEFAULT 22,
    username TEXT NOT NULL DEFAULT '',
    ssh_credential_id UUID REFERENCES ssh_credentials(id) ON DELETE SET NULL,
    scope TEXT NOT NULL CHECK (scope IN ('global', 'group')),
    group_name TEXT NOT NULL DEFAULT '',
    host_key_fingerprint TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_bastions_scope_group ON bastions (scope, group_name);

-- 8. vm_instances (created before vm_ssh_host_keys and vm_operations due to FKs)
CREATE TABLE vm_instances (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID NOT NULL REFERENCES cloud_accounts(id) ON DELETE CASCADE,
    provider TEXT NOT NULL CHECK (provider IN ('aws', 'azure', 'google')),
    region_id TEXT NOT NULL DEFAULT '',
    zone_id TEXT NOT NULL DEFAULT '',
    external_id TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT '',
    tags JSONB NOT NULL DEFAULT '{}'::jsonb,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    synced_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ,
    instance_type TEXT NOT NULL DEFAULT '',
    vcpu INT NOT NULL DEFAULT 0,
    memory_mb INT NOT NULL DEFAULT 0,
    os_type TEXT NOT NULL DEFAULT '',
    os_name TEXT NOT NULL DEFAULT '',
    image_id TEXT NOT NULL DEFAULT '',
    vpc_external_id TEXT NOT NULL DEFAULT '',
    subnet_external_id TEXT NOT NULL DEFAULT '',
    private_ips JSONB NOT NULL DEFAULT '[]'::jsonb,
    public_ips JSONB NOT NULL DEFAULT '[]'::jsonb,
    eip_external_id TEXT NOT NULL DEFAULT '',
    security_group_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
    billing_type TEXT NOT NULL DEFAULT '',
    power_state TEXT NOT NULL DEFAULT '',
    launched_at TIMESTAMPTZ,
    UNIQUE (account_id, region_id, external_id)
);

CREATE INDEX idx_vm_instances_tags ON vm_instances USING GIN (tags);
CREATE INDEX idx_vm_instances_active_account_region ON vm_instances (account_id, region_id) WHERE deleted_at IS NULL;
CREATE INDEX idx_vm_instances_active_provider_status ON vm_instances (provider, status) WHERE deleted_at IS NULL;

-- 9. vm_ssh_host_keys
CREATE TABLE vm_ssh_host_keys (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    vm_instance_id UUID NOT NULL REFERENCES vm_instances(id) ON DELETE CASCADE,
    target_ip TEXT NOT NULL,
    key_type TEXT NOT NULL DEFAULT '',
    fingerprint_sha256 TEXT NOT NULL,
    trusted_by UUID REFERENCES users(id) ON DELETE SET NULL,
    trusted_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (vm_instance_id, target_ip)
);

-- 10. disks
CREATE TABLE disks (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID NOT NULL REFERENCES cloud_accounts(id) ON DELETE CASCADE,
    provider TEXT NOT NULL CHECK (provider IN ('aws', 'azure', 'google')),
    region_id TEXT NOT NULL DEFAULT '',
    zone_id TEXT NOT NULL DEFAULT '',
    external_id TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT '',
    tags JSONB NOT NULL DEFAULT '{}'::jsonb,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    synced_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ,
    disk_type TEXT NOT NULL DEFAULT '',
    size_gb INT NOT NULL DEFAULT 0,
    is_system BOOLEAN NOT NULL DEFAULT false,
    attach_status TEXT NOT NULL DEFAULT '',
    vm_external_id TEXT NOT NULL DEFAULT '',
    delete_with_instance BOOLEAN NOT NULL DEFAULT false,
    iops INT NOT NULL DEFAULT 0,
    throughput_mbps INT NOT NULL DEFAULT 0,
    UNIQUE (account_id, region_id, external_id)
);

CREATE INDEX idx_disks_tags ON disks USING GIN (tags);
CREATE INDEX idx_disks_active_account_region_vm ON disks (account_id, region_id, vm_external_id) WHERE deleted_at IS NULL;

-- 11. eips
CREATE TABLE eips (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID NOT NULL REFERENCES cloud_accounts(id) ON DELETE CASCADE,
    provider TEXT NOT NULL CHECK (provider IN ('aws', 'azure', 'google')),
    region_id TEXT NOT NULL DEFAULT '',
    zone_id TEXT NOT NULL DEFAULT '',
    external_id TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT '',
    tags JSONB NOT NULL DEFAULT '{}'::jsonb,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    synced_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ,
    ip_address TEXT NOT NULL DEFAULT '',
    bandwidth_mbps INT NOT NULL DEFAULT 0,
    billing_type TEXT NOT NULL DEFAULT '',
    bind_status TEXT NOT NULL DEFAULT '',
    vm_external_id TEXT NOT NULL DEFAULT '',
    UNIQUE (account_id, region_id, external_id)
);

CREATE INDEX idx_eips_tags ON eips USING GIN (tags);
CREATE INDEX idx_eips_active_account_region_vm ON eips (account_id, region_id, vm_external_id) WHERE deleted_at IS NULL;
CREATE INDEX idx_eips_ip_address ON eips (ip_address) WHERE deleted_at IS NULL;

-- 12. security_groups
CREATE TABLE security_groups (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID NOT NULL REFERENCES cloud_accounts(id) ON DELETE CASCADE,
    provider TEXT NOT NULL CHECK (provider IN ('aws', 'azure', 'google')),
    region_id TEXT NOT NULL DEFAULT '',
    zone_id TEXT NOT NULL DEFAULT '',
    external_id TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT '',
    tags JSONB NOT NULL DEFAULT '{}'::jsonb,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    synced_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ,
    vpc_external_id TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    rules JSONB NOT NULL DEFAULT '[]'::jsonb,
    UNIQUE (account_id, region_id, external_id)
);

CREATE INDEX idx_security_groups_tags ON security_groups USING GIN (tags);
CREATE INDEX idx_security_groups_active_account_region ON security_groups (account_id, region_id) WHERE deleted_at IS NULL;

-- 13. vpcs
CREATE TABLE vpcs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID NOT NULL REFERENCES cloud_accounts(id) ON DELETE CASCADE,
    provider TEXT NOT NULL CHECK (provider IN ('aws', 'azure', 'google')),
    region_id TEXT NOT NULL DEFAULT '',
    zone_id TEXT NOT NULL DEFAULT '',
    external_id TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT '',
    tags JSONB NOT NULL DEFAULT '{}'::jsonb,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    synced_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ,
    cidr_block TEXT NOT NULL DEFAULT '',
    is_default BOOLEAN NOT NULL DEFAULT false,
    UNIQUE (account_id, region_id, external_id)
);

CREATE INDEX idx_vpcs_tags ON vpcs USING GIN (tags);
CREATE INDEX idx_vpcs_active_account_region ON vpcs (account_id, region_id) WHERE deleted_at IS NULL;

-- 14. subnets
CREATE TABLE subnets (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID NOT NULL REFERENCES cloud_accounts(id) ON DELETE CASCADE,
    provider TEXT NOT NULL CHECK (provider IN ('aws', 'azure', 'google')),
    region_id TEXT NOT NULL DEFAULT '',
    zone_id TEXT NOT NULL DEFAULT '',
    external_id TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT '',
    tags JSONB NOT NULL DEFAULT '{}'::jsonb,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    synced_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ,
    vpc_external_id TEXT NOT NULL DEFAULT '',
    cidr_block TEXT NOT NULL DEFAULT '',
    available_ip_count INT NOT NULL DEFAULT 0,
    is_default BOOLEAN NOT NULL DEFAULT false,
    UNIQUE (account_id, region_id, external_id)
);

CREATE INDEX idx_subnets_tags ON subnets USING GIN (tags);
CREATE INDEX idx_subnets_active_account_region_vpc ON subnets (account_id, region_id, vpc_external_id) WHERE deleted_at IS NULL;

-- 15. snapshots
CREATE TABLE snapshots (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID NOT NULL REFERENCES cloud_accounts(id) ON DELETE CASCADE,
    provider TEXT NOT NULL CHECK (provider IN ('aws', 'azure', 'google')),
    region_id TEXT NOT NULL DEFAULT '',
    zone_id TEXT NOT NULL DEFAULT '',
    external_id TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT '',
    tags JSONB NOT NULL DEFAULT '{}'::jsonb,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    synced_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ,
    disk_external_id TEXT NOT NULL DEFAULT '',
    size_gb INT NOT NULL DEFAULT 0,
    created_at_cloud TIMESTAMPTZ,
    UNIQUE (account_id, region_id, external_id)
);

CREATE INDEX idx_snapshots_tags ON snapshots USING GIN (tags);
CREATE INDEX idx_snapshots_active_account_region ON snapshots (account_id, region_id) WHERE deleted_at IS NULL;

-- 16. images
CREATE TABLE images (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID NOT NULL REFERENCES cloud_accounts(id) ON DELETE CASCADE,
    provider TEXT NOT NULL CHECK (provider IN ('aws', 'azure', 'google')),
    region_id TEXT NOT NULL DEFAULT '',
    zone_id TEXT NOT NULL DEFAULT '',
    external_id TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT '',
    tags JSONB NOT NULL DEFAULT '{}'::jsonb,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    synced_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ,
    os_type TEXT NOT NULL DEFAULT '',
    os_arch TEXT NOT NULL DEFAULT '',
    size_gb INT NOT NULL DEFAULT 0,
    owner_type TEXT NOT NULL DEFAULT '',
    UNIQUE (account_id, region_id, external_id)
);

CREATE INDEX idx_images_tags ON images USING GIN (tags);
CREATE INDEX idx_images_active_account_region ON images (account_id, region_id) WHERE deleted_at IS NULL;

-- 17. metadata_cache
CREATE TABLE metadata_cache (
    provider TEXT NOT NULL CHECK (provider IN ('aws', 'azure', 'google')),
    cloud_env TEXT NOT NULL DEFAULT '',
    region_id TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL,
    filter_key TEXT NOT NULL DEFAULT '',
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    expires_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (provider, cloud_env, region_id, kind, filter_key)
);

CREATE INDEX idx_metadata_cache_expires_at ON metadata_cache (expires_at);

-- 18. sync_tasks
CREATE TABLE sync_tasks (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    parent_id UUID REFERENCES sync_tasks(id) ON DELETE CASCADE,
    account_id UUID NOT NULL REFERENCES cloud_accounts(id) ON DELETE CASCADE,
    region_id TEXT NOT NULL DEFAULT '',
    trigger_source TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending',
    stats JSONB NOT NULL DEFAULT '{}'::jsonb,
    error_message TEXT NOT NULL DEFAULT '',
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ
);

CREATE INDEX idx_sync_tasks_account_started ON sync_tasks (account_id, started_at DESC);
CREATE INDEX idx_sync_tasks_parent_id ON sync_tasks (parent_id);
CREATE INDEX idx_sync_tasks_status ON sync_tasks (status);

-- 19. vm_operations
CREATE TABLE vm_operations (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id UUID NOT NULL REFERENCES cloud_accounts(id) ON DELETE CASCADE,
    region_id TEXT NOT NULL DEFAULT '',
    vm_instance_id UUID REFERENCES vm_instances(id) ON DELETE SET NULL,
    action TEXT NOT NULL,
    params_summary JSONB NOT NULL DEFAULT '{}'::jsonb,
    status TEXT NOT NULL DEFAULT 'pending',
    error_message TEXT NOT NULL DEFAULT '',
    initiated_by UUID REFERENCES users(id) ON DELETE SET NULL,
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ
);

CREATE INDEX idx_vm_operations_vm_started ON vm_operations (vm_instance_id, started_at DESC);
CREATE INDEX idx_vm_operations_account_started ON vm_operations (account_id, started_at DESC);
CREATE INDEX idx_vm_operations_status ON vm_operations (status);

-- +goose Down
DROP TABLE IF EXISTS vm_operations;
DROP TABLE IF EXISTS sync_tasks;
DROP TABLE IF EXISTS metadata_cache;
DROP TABLE IF EXISTS images;
DROP TABLE IF EXISTS snapshots;
DROP TABLE IF EXISTS subnets;
DROP TABLE IF EXISTS vpcs;
DROP TABLE IF EXISTS security_groups;
DROP TABLE IF EXISTS eips;
DROP TABLE IF EXISTS disks;
DROP TABLE IF EXISTS vm_ssh_host_keys;
DROP TABLE IF EXISTS vm_instances;
DROP TABLE IF EXISTS bastions;
DROP TABLE IF EXISTS ssh_credentials;
DROP TABLE IF EXISTS cloud_account_regions;
DROP TABLE IF EXISTS audit_logs;
DROP TABLE IF EXISTS user_grants;
DROP TABLE IF EXISTS cloud_accounts;
DROP TABLE IF EXISTS users;

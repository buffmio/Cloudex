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

import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Camera, Layers, Plus, Search } from 'lucide-react';
import { useEffect, useId, useMemo, useState, type FormEvent } from 'react';
import { ProviderMark } from '../components/cloud/ProviderMark';
import { useOperationCenter } from '../components/layout/OperationTrackerBar';
import { PageBody, TopBar } from '../components/layout/TopBar';
import {
  buildResourceQueryString,
  ConfirmActionModal,
  CopyIdButton,
  extractErrorMessage,
  ModalDialog,
  PaginationBar,
  ProviderFilterTabs,
  type AccountOption,
} from '../components/resources/ResourceShared';
import { Button } from '../components/ui/Button';
import { EmptyState } from '../components/ui/EmptyState';
import { ErrorState } from '../components/ui/ErrorState';
import { Input } from '../components/ui/Input';
import { RefreshButton } from '../components/ui/RefreshButton';
import { Select } from '../components/ui/Select';
import { TableSkeleton } from '../components/ui/Skeleton';
import { StatusPill, type StatusState } from '../components/ui/StatusPill';
import { apiFetch, apiFetchWithMeta } from '../lib/api';
import { useAuth } from '../lib/auth';
import type { CloudProvider } from '../lib/capabilities';
import { formatDateTime, formatOsType, formatResourceId } from '../lib/format';
import { handleTabListKeyDown, isImeComposing } from '../lib/keyboard';
import type { DiskItem } from './DisksPage';

export interface SnapshotItem {
  id: string;
  account_id: string;
  account_name?: string;
  group_name?: string;
  provider: CloudProvider;
  region_id: string;
  zone_id: string;
  external_id: string;
  name: string;
  status: string;
  disk_external_id: string;
  size_gb: number;
  created_at_cloud?: string | null;
  tags: Record<string, string>;
  synced_at?: string | null;
}

export interface CustomImageItem {
  id: string;
  account_id: string;
  account_name?: string;
  group_name?: string;
  provider: CloudProvider;
  region_id: string;
  zone_id: string;
  external_id: string;
  name: string;
  status: string;
  os_type: string;
  os_arch: string;
  size_gb: number;
  owner_type: string;
  tags: Record<string, string>;
  synced_at?: string | null;
}

type SnapTab = 'snapshots' | 'images';

const SNAP_TAB_VALUES: readonly SnapTab[] = ['snapshots', 'images'];

function resourceReadyStatus(status: string): { state: StatusState; label: string } {
  const st = status.trim().toLowerCase();
  if (st === 'error' || st === 'failed') {
    return { state: 'danger', label: '异常' };
  }
  if (st === 'creating' || st === 'pending') {
    return { state: 'warning', label: '创建中' };
  }
  if (st === 'ready' || st === 'available' || st === 'completed') {
    return { state: 'running', label: '可用' };
  }
  return { state: 'stopped', label: status || '未知' };
}

/**
 * Screen 11: Disk Snapshots (create from disk / delete) & Owned Custom Images (list / delete) (Doop tofaVh7St-).
 */
export function SnapshotsImagesPage() {
  const { isLoading: authLoading, hasRole } = useAuth();
  const canWrite = hasRole('admin', 'operator');
  const queryClient = useQueryClient();
  const { notify } = useOperationCenter();

  const [activeTab, setActiveTab] = useState<SnapTab>('snapshots');
  const tabBaseId = useId();
  const snapsTabId = `${tabBaseId}-tab-snapshots`;
  const imagesTabId = `${tabBaseId}-tab-images`;
  const snapsPanelId = `${tabBaseId}-panel-snapshots`;
  const imagesPanelId = `${tabBaseId}-panel-images`;

  // Snapshots state
  const [snapProvider, setSnapProvider] = useState<'' | CloudProvider>('');
  const [snapAccountId, setSnapAccountId] = useState('');
  const [snapQDraft, setSnapQDraft] = useState('');
  const [snapQ, setSnapQ] = useState('');
  const [snapPage, setSnapPage] = useState(1);
  const [snapPageSize, setSnapPageSize] = useState(20);

  // Images state
  const [imgProvider, setImgProvider] = useState<'' | CloudProvider>('');
  const [imgAccountId, setImgAccountId] = useState('');
  const [imgOsType, setImgOsType] = useState('');
  const [imgQDraft, setImgQDraft] = useState('');
  const [imgQ, setImgQ] = useState('');
  const [imgPage, setImgPage] = useState(1);
  const [imgPageSize, setImgPageSize] = useState(20);

  // Modals
  const [createSnapOpen, setCreateSnapOpen] = useState(false);
  const [deleteSnap, setDeleteSnap] = useState<SnapshotItem | null>(null);
  const [deleteImage, setDeleteImage] = useState<CustomImageItem | null>(null);

  useEffect(() => {
    const timer = window.setTimeout(() => {
      const next = snapQDraft.trim();
      if (next !== snapQ) {
        setSnapQ(next);
        setSnapPage(1);
      }
    }, 250);
    return () => window.clearTimeout(timer);
  }, [snapQDraft, snapQ]);

  useEffect(() => {
    const timer = window.setTimeout(() => {
      const next = imgQDraft.trim();
      if (next !== imgQ) {
        setImgQ(next);
        setImgPage(1);
      }
    }, 250);
    return () => window.clearTimeout(timer);
  }, [imgQDraft, imgQ]);

  const snapQueryString = useMemo(
    () =>
      buildResourceQueryString({
        provider: snapProvider,
        account_id: snapAccountId,
        q: snapQ,
        page: snapPage,
        page_size: snapPageSize,
      }),
    [snapProvider, snapAccountId, snapQ, snapPage, snapPageSize],
  );

  const imgQueryString = useMemo(
    () =>
      buildResourceQueryString({
        provider: imgProvider,
        account_id: imgAccountId,
        os_type: imgOsType,
        owner_type: 'self',
        q: imgQ,
        page: imgPage,
        page_size: imgPageSize,
      }),
    [imgProvider, imgAccountId, imgOsType, imgQ, imgPage, imgPageSize],
  );

  const snapshotsQuery = useQuery({
    queryKey: ['snapshots', 'list', snapQueryString],
    queryFn: () => apiFetchWithMeta<SnapshotItem[]>(`/api/v1/snapshots?${snapQueryString}`),
    enabled: !authLoading,
  });

  const imagesQuery = useQuery({
    queryKey: ['images', 'owned-list', imgQueryString],
    queryFn: () => apiFetchWithMeta<CustomImageItem[]>(`/api/v1/images?${imgQueryString}`),
    enabled: !authLoading,
  });

  const accountsQuery = useQuery({
    queryKey: ['accounts', 'options'],
    queryFn: () => apiFetch<AccountOption[]>('/api/v1/accounts'),
    enabled: !authLoading,
  });

  const snapshots = snapshotsQuery.data?.data ?? [];
  const snapMeta = snapshotsQuery.data?.meta;
  const snapTotal = snapMeta?.total ?? snapshots.length;
  const snapTotalPages =
    snapMeta?.total_pages ?? (snapTotal > 0 ? Math.ceil(snapTotal / snapPageSize) : 0);

  const images = imagesQuery.data?.data ?? [];
  const imgMeta = imagesQuery.data?.meta;
  const imgTotal = imgMeta?.total ?? images.length;
  const imgTotalPages =
    imgMeta?.total_pages ?? (imgTotal > 0 ? Math.ceil(imgTotal / imgPageSize) : 0);

  const accounts = accountsQuery.data ?? [];

  const deleteSnapshotMutation = useMutation({
    mutationFn: (snapId: string) =>
      apiFetch<{ deleted: boolean; id: string }>(`/api/v1/snapshots/${snapId}`, {
        method: 'DELETE',
      }),
    onSuccess: () => {
      const targetName = deleteSnap?.name || formatResourceId(deleteSnap?.external_id) || '';
      notify({
        tone: 'success',
        title: '磁盘快照已删除',
        message: targetName || undefined,
      });
      setDeleteSnap(null);
      void queryClient.invalidateQueries({ queryKey: ['snapshots'] });
    },
    onError: () => {},
  });

  const deleteImageMutation = useMutation({
    mutationFn: (imgId: string) =>
      apiFetch<{ deleted: boolean; id: string }>(`/api/v1/images/${imgId}`, {
        method: 'DELETE',
      }),
    onSuccess: () => {
      const targetName = deleteImage?.name || formatResourceId(deleteImage?.external_id) || '';
      notify({
        tone: 'success',
        title: '自有镜像已删除',
        message: targetName || undefined,
      });
      setDeleteImage(null);
      void queryClient.invalidateQueries({ queryKey: ['images'] });
    },
    onError: () => {},
  });

  const hasSnapFilters = Boolean(snapProvider || snapAccountId || snapQ || snapQDraft);
  const hasImgFilters = Boolean(imgProvider || imgAccountId || imgOsType || imgQ || imgQDraft);

  const resetSnapFilters = () => {
    setSnapProvider('');
    setSnapAccountId('');
    setSnapQDraft('');
    setSnapQ('');
    setSnapPage(1);
  };

  const resetImgFilters = () => {
    setImgProvider('');
    setImgAccountId('');
    setImgOsType('');
    setImgQDraft('');
    setImgQ('');
    setImgPage(1);
  };

  return (
    <>
      <TopBar
        title="快照与镜像"
        subtitle={`${snapTotal} 个快照 / ${imgTotal} 个自有镜像`}
        actions={
          <>
            <RefreshButton
              isFetching={
                activeTab === 'snapshots' ? snapshotsQuery.isFetching : imagesQuery.isFetching
              }
              onRefresh={() =>
                activeTab === 'snapshots' ? snapshotsQuery.refetch() : imagesQuery.refetch()
              }
            />
            {activeTab === 'snapshots' && canWrite && (
              <Button tone="primary" size="md" onClick={() => setCreateSnapOpen(true)}>
                <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                <span>创建快照</span>
              </Button>
            )}
          </>
        }
      />

      {/* Full-Bleed Sticky Secondary Tab Bar below TopBar */}
      <div className="sticky top-14 z-10 bg-[var(--color-surface)] border-b border-[var(--color-border)] px-6 xl:px-8 shrink-0">
        <div
          role="tablist"
          aria-label="快照与镜像视图切换"
          className="w-full max-w-[1440px] mx-auto h-12 flex items-center gap-6"
        >
          <button
            id={snapsTabId}
            type="button"
            role="tab"
            aria-selected={activeTab === 'snapshots'}
            aria-controls={snapsPanelId}
            tabIndex={activeTab === 'snapshots' ? 0 : -1}
            onClick={() => setActiveTab('snapshots')}
            onKeyDown={(e) => handleTabListKeyDown(e, SNAP_TAB_VALUES, activeTab, setActiveTab)}
            className={[
              'relative h-12 inline-flex items-center gap-1.5 text-[13px] font-medium cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] whitespace-nowrap shrink-0',
              activeTab === 'snapshots'
                ? 'text-[var(--color-ink)] after:content-[""] after:absolute after:inset-x-0 after:bottom-0 after:border-b-2 after:border-[var(--color-ink)] forced-colors:after:border-[Highlight]'
                : 'text-[var(--color-ink-secondary)] hover:text-[var(--color-ink)]',
            ].join(' ')}
          >
            <span>磁盘快照</span>
            <span
              className={[
                'font-mono text-[12px] font-medium tabular-nums leading-4',
                activeTab === 'snapshots' ? 'text-[var(--color-ink)]' : 'text-[var(--color-ink-muted)]',
              ].join(' ')}
            >
              {snapTotal}
            </span>
          </button>

          <button
            id={imagesTabId}
            type="button"
            role="tab"
            aria-selected={activeTab === 'images'}
            aria-controls={imagesPanelId}
            tabIndex={activeTab === 'images' ? 0 : -1}
            onClick={() => setActiveTab('images')}
            onKeyDown={(e) => handleTabListKeyDown(e, SNAP_TAB_VALUES, activeTab, setActiveTab)}
            className={[
              'relative h-12 inline-flex items-center gap-1.5 text-[13px] font-medium cursor-pointer transition-colors duration-150 ease-[var(--ease-out)] whitespace-nowrap shrink-0',
              activeTab === 'images'
                ? 'text-[var(--color-ink)] after:content-[""] after:absolute after:inset-x-0 after:bottom-0 after:border-b-2 after:border-[var(--color-ink)] forced-colors:after:border-[Highlight]'
                : 'text-[var(--color-ink-secondary)] hover:text-[var(--color-ink)]',
            ].join(' ')}
          >
            <span>自有镜像</span>
            <span
              className={[
                'font-mono text-[12px] font-medium tabular-nums leading-4',
                activeTab === 'images' ? 'text-[var(--color-ink)]' : 'text-[var(--color-ink-muted)]',
              ].join(' ')}
            >
              {imgTotal}
            </span>
          </button>
        </div>
      </div>

      <PageBody>
        {activeTab === 'snapshots' ? (
          <section
            id={snapsPanelId}
            role="tabpanel"
            aria-labelledby={snapsTabId}
            aria-busy={authLoading || snapshotsQuery.isLoading || undefined}
            className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0"
          >
            <div className="px-4 py-3 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-3">
              <ProviderFilterTabs
                value={snapProvider}
                onChange={(next) => {
                  setSnapProvider(next);
                  setSnapPage(1);
                }}
              />

              <div className="flex flex-wrap items-center gap-2">
                <Select
                  ariaLabel="按云账号筛选快照"
                  size="sm"
                  value={snapAccountId}
                  onChange={(val) => {
                    setSnapAccountId(val);
                    setSnapPage(1);
                  }}
                  options={[
                    { value: '', label: '账号：全部' },
                    ...accounts.map((acc) => ({ value: acc.id, label: acc.name })),
                  ]}
                  className="min-w-[132px] max-w-[220px]"
                />

                <Input
                  id="snapshots-search"
                  name="snapshots_search"
                  size="sm"
                  leadingIcon={<Search size={14} strokeWidth={1.5} aria-hidden="true" />}
                  wrapperClassName="w-[220px]"
                  type="search"
                  value={snapQDraft}
                  onChange={(e) => setSnapQDraft(e.target.value)}
                  onKeyDown={(e) => {
                    if (isImeComposing(e)) return;
                    if (e.key === 'Enter') {
                      e.preventDefault();
                      setSnapQ(snapQDraft.trim());
                      setSnapPage(1);
                    }
                  }}
                  placeholder="搜索名称、ID 或云盘"
                  aria-label="搜索名称、ID 或云盘"
                />

                {hasSnapFilters && (
                  <Button tone="ghost" size="sm" onClick={resetSnapFilters}>
                    重置筛选
                  </Button>
                )}
              </div>
            </div>

            {authLoading || snapshotsQuery.isLoading ? (
              <TableSkeleton rows={5} columns={canWrite ? 6 : 5} />
            ) : snapshotsQuery.isError ? (
              <ErrorState
                variant="block"
                message={`加载快照失败：${extractErrorMessage(snapshotsQuery.error, '请稍后重试')}`}
                onRetry={() => void snapshotsQuery.refetch()}
              />
            ) : snapshots.length === 0 ? (
              <EmptyState
                icon={Camera}
                title={hasSnapFilters ? '无匹配快照' : '暂无快照'}
                description={
                  hasSnapFilters
                    ? '没有符合当前筛选条件的磁盘快照，可调整条件或重置筛选'
                    : canWrite
                      ? '可选择已有云盘创建磁盘快照用于备份与恢复'
                      : '暂无纳管磁盘快照，请联系管理员同步云账号'
                }
                action={
                  hasSnapFilters ? (
                    <Button tone="secondary" size="sm" onClick={resetSnapFilters}>
                      重置筛选
                    </Button>
                  ) : canWrite ? (
                    <Button tone="secondary" size="sm" onClick={() => setCreateSnapOpen(true)}>
                      <Plus size={14} strokeWidth={1.5} aria-hidden="true" />
                      <span>创建快照</span>
                    </Button>
                  ) : undefined
                }
              />
            ) : (
              <div
                className="overflow-x-auto"
                tabIndex={0}
                role="region"
                aria-label="磁盘快照列表"
              >
                <table className="w-full border-collapse">
                  <thead>
                    <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">快照名称 / ID</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">云账号</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">源云盘 / 容量</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">状态</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">创建时间</th>
                      {canWrite && (
                        <th scope="col" className="py-2.5 px-3 text-right whitespace-nowrap">操作</th>
                      )}
                    </tr>
                  </thead>
                  <tbody>
                    {snapshots.map((snap) => {
                      const st = resourceReadyStatus(snap.status);
                      const accountLabel = snap.account_name || snap.account_id;
                      return (
                        <tr
                          key={snap.id}
                          className="bg-[var(--color-surface)] border-b last:border-b-0 border-[var(--color-border)] hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]"
                        >
                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <div className="max-w-[196px] xl:max-w-[240px]">
                              <div className="flex items-center gap-1.5 font-mono text-[13px] font-medium text-[var(--color-ink)]">
                                <span className="truncate" title={snap.name || snap.external_id}>
                                  {snap.name || formatResourceId(snap.external_id)}
                                </span>
                                <CopyIdButton value={snap.external_id} label="快照 ID" />
                              </div>
                              <div
                                title={snap.external_id}
                                className="mt-0.5 font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)] truncate"
                              >
                                {formatResourceId(snap.external_id)}
                              </div>
                            </div>
                          </td>

                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <ProviderMark
                              provider={snap.provider}
                              label={accountLabel}
                              subtitle={snap.region_id}
                              subtitleClassName="font-mono"
                              className="max-w-[176px] xl:max-w-[220px]"
                            />
                          </td>

                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <div className="max-w-[168px] xl:max-w-[208px]">
                              <div
                                className="font-mono text-[12px] text-[var(--color-ink)] truncate"
                                title={snap.disk_external_id || undefined}
                              >
                                {formatResourceId(snap.disk_external_id) || '—'}
                              </div>
                              <div className="mt-0.5 font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)]">
                                {snap.size_gb > 0 ? `${snap.size_gb} GiB` : '—'}
                              </div>
                            </div>
                          </td>

                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <StatusPill state={st.state} label={st.label} />
                          </td>

                          <td className="py-3 px-3 whitespace-nowrap align-middle font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)]">
                            {formatDateTime(snap.created_at_cloud ?? snap.synced_at)}
                          </td>

                          {canWrite && (
                            <td className="py-3 px-3 text-right whitespace-nowrap align-middle">
                              <Button
                                tone="danger"
                                size="xs"
                                onClick={() => {
                                  deleteSnapshotMutation.reset();
                                  setDeleteSnap(snap);
                                }}
                              >
                                删除
                              </Button>
                            </td>
                          )}
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}

            {snapTotal > 0 && (
              <PaginationBar
                total={snapTotal}
                unitLabel="个快照"
                page={snapPage}
                pageSize={snapPageSize}
                totalPages={snapTotalPages}
                onPageChange={setSnapPage}
                onPageSizeChange={(nextSize) => {
                  setSnapPageSize(nextSize);
                  setSnapPage(1);
                }}
              />
            )}
          </section>
        ) : (
          <section
            id={imagesPanelId}
            role="tabpanel"
            aria-labelledby={imagesTabId}
            aria-busy={authLoading || imagesQuery.isLoading || undefined}
            className="bg-[var(--color-surface)] border border-[var(--color-border)] rounded-[12px] shadow-[var(--shadow-xs)] overflow-hidden shrink-0"
          >
            <div className="px-4 py-3 border-b border-[var(--color-border)] flex flex-wrap items-center justify-between gap-3">
              <ProviderFilterTabs
                value={imgProvider}
                onChange={(next) => {
                  setImgProvider(next);
                  setImgPage(1);
                }}
              />

              <div className="flex flex-wrap items-center gap-2">
                <Select
                  ariaLabel="按云账号筛选镜像"
                  size="sm"
                  value={imgAccountId}
                  onChange={(val) => {
                    setImgAccountId(val);
                    setImgPage(1);
                  }}
                  options={[
                    { value: '', label: '账号：全部' },
                    ...accounts.map((acc) => ({ value: acc.id, label: acc.name })),
                  ]}
                  className="min-w-[132px] max-w-[220px]"
                />

                <Select
                  ariaLabel="按系统类型筛选"
                  size="sm"
                  value={imgOsType}
                  onChange={(val) => {
                    setImgOsType(val);
                    setImgPage(1);
                  }}
                  options={[
                    { value: '', label: '系统：全部' },
                    { value: 'linux', label: 'Linux' },
                    { value: 'windows', label: 'Windows' },
                  ]}
                  className="min-w-[120px]"
                />

                <Input
                  id="images-search"
                  name="images_search"
                  size="sm"
                  leadingIcon={<Search size={14} strokeWidth={1.5} aria-hidden="true" />}
                  wrapperClassName="w-[220px]"
                  type="search"
                  value={imgQDraft}
                  onChange={(e) => setImgQDraft(e.target.value)}
                  onKeyDown={(e) => {
                    if (isImeComposing(e)) return;
                    if (e.key === 'Enter') {
                      e.preventDefault();
                      setImgQ(imgQDraft.trim());
                      setImgPage(1);
                    }
                  }}
                  placeholder="搜索名称或 ID"
                  aria-label="搜索名称或 ID"
                />

                {hasImgFilters && (
                  <Button tone="ghost" size="sm" onClick={resetImgFilters}>
                    重置筛选
                  </Button>
                )}
              </div>
            </div>

            {authLoading || imagesQuery.isLoading ? (
              <TableSkeleton rows={5} columns={canWrite ? 6 : 5} />
            ) : imagesQuery.isError ? (
              <ErrorState
                variant="block"
                message={`加载自有镜像失败：${extractErrorMessage(imagesQuery.error, '请稍后重试')}`}
                onRetry={() => void imagesQuery.refetch()}
              />
            ) : images.length === 0 ? (
              <EmptyState
                icon={Layers}
                title={hasImgFilters ? '无匹配镜像' : '暂无自有镜像'}
                description={
                  hasImgFilters
                    ? '没有符合当前筛选条件的自有镜像，可调整条件或重置筛选'
                    : '可在云主机详情页「更多操作 → 保存镜像」生成自定义镜像'
                }
                action={
                  hasImgFilters ? (
                    <Button tone="secondary" size="sm" onClick={resetImgFilters}>
                      重置筛选
                    </Button>
                  ) : undefined
                }
              />
            ) : (
              <div
                className="overflow-x-auto"
                tabIndex={0}
                role="region"
                aria-label="自有镜像列表"
              >
                <table className="w-full border-collapse">
                  <thead>
                    <tr className="bg-[var(--color-ground)] border-b border-[var(--color-border)] text-left text-[12px] font-medium text-[var(--color-ink-muted)]">
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">镜像名称 / ID</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">云账号</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">系统 / 容量</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">状态</th>
                      <th scope="col" className="py-2.5 px-3 whitespace-nowrap">同步时间</th>
                      {canWrite && (
                        <th scope="col" className="py-2.5 px-3 text-right whitespace-nowrap">操作</th>
                      )}
                    </tr>
                  </thead>
                  <tbody>
                    {images.map((img) => {
                      const st = resourceReadyStatus(img.status);
                      const accountLabel = img.account_name || img.account_id;
                      return (
                        <tr
                          key={img.id}
                          className="bg-[var(--color-surface)] border-b last:border-b-0 border-[var(--color-border)] hover:bg-[var(--color-surface-subtle)] transition-colors duration-150 ease-[var(--ease-out)]"
                        >
                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <div className="max-w-[196px] xl:max-w-[240px]">
                              <div className="flex items-center gap-1.5 font-mono text-[13px] font-medium text-[var(--color-ink)]">
                                <span className="truncate" title={img.name || img.external_id}>
                                  {img.name || formatResourceId(img.external_id)}
                                </span>
                                <CopyIdButton value={img.external_id} label="镜像 ID" />
                              </div>
                              <div
                                title={img.external_id}
                                className="mt-0.5 font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)] truncate"
                              >
                                {formatResourceId(img.external_id)}
                              </div>
                            </div>
                          </td>

                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <ProviderMark
                              provider={img.provider}
                              label={accountLabel}
                              subtitle={img.region_id}
                              subtitleClassName="font-mono"
                              className="max-w-[176px] xl:max-w-[220px]"
                            />
                          </td>

                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <div className="flex items-center gap-1.5">
                              <span className="inline-flex items-center h-5 px-1.5 rounded-[4px] bg-[var(--color-surface-hover)] border border-[var(--color-border)] font-mono text-[11px] text-[var(--color-ink-secondary)]">
                                {formatOsType(img.os_type)}
                              </span>
                              {img.os_arch && (
                                <span
                                  title={img.os_arch}
                                  className="font-mono text-[12px] text-[var(--color-ink-muted)]"
                                >
                                  {img.os_arch}
                                </span>
                              )}
                            </div>
                            <div className="mt-0.5 font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)]">
                              {img.size_gb > 0 ? `${img.size_gb} GiB` : '—'}
                            </div>
                          </td>

                          <td className="py-3 px-3 whitespace-nowrap align-middle">
                            <StatusPill state={st.state} label={st.label} />
                          </td>

                          <td className="py-3 px-3 whitespace-nowrap align-middle font-mono text-[12px] tabular-nums text-[var(--color-ink-muted)]">
                            {formatDateTime(img.synced_at)}
                          </td>

                          {canWrite && (
                            <td className="py-3 px-3 text-right whitespace-nowrap align-middle">
                              <Button
                                tone="danger"
                                size="xs"
                                onClick={() => {
                                  deleteImageMutation.reset();
                                  setDeleteImage(img);
                                }}
                              >
                                删除
                              </Button>
                            </td>
                          )}
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}

            {imgTotal > 0 && (
              <PaginationBar
                total={imgTotal}
                unitLabel="个自有镜像"
                page={imgPage}
                pageSize={imgPageSize}
                totalPages={imgTotalPages}
                onPageChange={setImgPage}
                onPageSizeChange={(nextSize) => {
                  setImgPageSize(nextSize);
                  setImgPage(1);
                }}
              />
            )}
          </section>
        )}
      </PageBody>

      <CreateSnapshotModal
        open={createSnapOpen}
        onClose={() => setCreateSnapOpen(false)}
        onCreated={(snap) => {
          setCreateSnapOpen(false);
          notify({
            tone: 'success',
            title: '磁盘快照已创建',
            message: snap.name || formatResourceId(snap.external_id),
          });
          void queryClient.invalidateQueries({ queryKey: ['snapshots'] });
        }}
      />

      <ConfirmActionModal
        open={Boolean(deleteSnap)}
        title="删除快照"
        description={
          deleteSnap
            ? `确认永久删除快照「${deleteSnap.name || formatResourceId(deleteSnap.external_id)}」？删除后不可恢复`
            : ''
        }
        confirmLabel="确认删除"
        isPending={deleteSnapshotMutation.isPending}
        errorMessage={
          deleteSnapshotMutation.isError
            ? extractErrorMessage(deleteSnapshotMutation.error, '删除快照失败')
            : null
        }
        onClose={() => {
          deleteSnapshotMutation.reset();
          setDeleteSnap(null);
        }}
        onConfirm={() => {
          if (deleteSnapshotMutation.isPending || !deleteSnap) return;
          deleteSnapshotMutation.mutate(deleteSnap.id);
        }}
      />

      <ConfirmActionModal
        open={Boolean(deleteImage)}
        title="删除镜像"
        description={
          deleteImage
            ? `确认删除镜像「${deleteImage.name || formatResourceId(deleteImage.external_id)}」？删除后无法再用于创建或重装实例`
            : ''
        }
        confirmLabel="确认删除"
        isPending={deleteImageMutation.isPending}
        errorMessage={
          deleteImageMutation.isError
            ? extractErrorMessage(deleteImageMutation.error, '删除镜像失败')
            : null
        }
        onClose={() => {
          deleteImageMutation.reset();
          setDeleteImage(null);
        }}
        onConfirm={() => {
          if (deleteImageMutation.isPending || !deleteImage) return;
          deleteImageMutation.mutate(deleteImage.id);
        }}
      />
    </>
  );
}

function CreateSnapshotModal({
  open,
  onClose,
  onCreated,
}: {
  open: boolean;
  onClose: () => void;
  onCreated: (snap: SnapshotItem) => void;
}) {
  const [diskId, setDiskId] = useState('');
  const [name, setName] = useState('');
  const [description, setDescription] = useState('');
  const [validationError, setValidationError] = useState<string | null>(null);

  const disksQuery = useQuery({
    queryKey: ['disks', 'snapshot-sources'],
    queryFn: () => apiFetch<DiskItem[]>('/api/v1/disks?page=1&page_size=100'),
    enabled: open,
  });

  const disks = useMemo(() => disksQuery.data ?? [], [disksQuery.data]);

  const createMutation = useMutation({
    mutationFn: (payload: Record<string, unknown>) =>
      apiFetch<SnapshotItem>('/api/v1/snapshots', {
        method: 'POST',
        json: payload,
      }),
    onSuccess: onCreated,
  });
  const resetCreateMutation = createMutation.reset;

  useEffect(() => {
    resetCreateMutation();
    if (!open) {
      setValidationError(null);
      setName('');
      setDescription('');
    }
  }, [open, resetCreateMutation]);

  useEffect(() => {
    if (!open) return;
    if (disks.length > 0 && !disks.some((d) => d.id === diskId)) {
      setDiskId(disks[0].id);
    }
  }, [open, disks, diskId]);

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    if (createMutation.isPending) return;
    setValidationError(null);
    createMutation.reset();

    if (!diskId || !name.trim()) {
      setValidationError('请选择源云盘并填写快照名称');
      return;
    }

    const payload: Record<string, unknown> = {
      disk_id: diskId,
      name: name.trim(),
    };
    if (description.trim()) {
      payload.description = description.trim();
    }
    createMutation.mutate(payload);
  };

  return (
    <ModalDialog
      open={open}
      title="创建快照"
      isPending={createMutation.isPending}
      onClose={onClose}
      footer={
        <>
          <Button
            tone="secondary"
            size="md"
            disabled={createMutation.isPending}
            onClick={onClose}
          >
            取消
          </Button>
          <Button
            tone="primary"
            size="md"
            type="submit"
            form="create-snapshot-form"
            loading={createMutation.isPending}
          >
            确认创建
          </Button>
        </>
      }
    >
      <form id="create-snapshot-form" onSubmit={handleSubmit} className="flex flex-col gap-3">
        <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
          <span>源云盘</span>
          <Select
            ariaLabel="源云盘"
            size="sm"
            disabled={createMutation.isPending}
            value={diskId}
            onChange={setDiskId}
            placeholder="暂无可用云盘"
            options={disks.map((d) => ({
              value: d.id,
              label: `${d.name || formatResourceId(d.external_id)} (${d.size_gb} GiB · ${d.region_id})`,
            }))}
            className="w-full font-normal"
          />
        </label>

        <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
          <span>快照名称</span>
          <Input
            size="sm"
            type="text"
            aria-label="快照名称"
            disabled={createMutation.isPending}
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="snap-pre-upgrade-01"
            className="font-mono font-normal"
          />
        </label>

        <label className="flex flex-col gap-1 text-[12px] font-medium text-[var(--color-ink)]">
          <span>描述（可选）</span>
          <Input
            size="sm"
            type="text"
            aria-label="描述"
            disabled={createMutation.isPending}
            value={description}
            onChange={(e) => setDescription(e.target.value)}
            className="font-normal"
          />
        </label>

        {(validationError || createMutation.isError) && (
          <div
            role="alert"
            className="rounded-[6px] border border-[var(--color-status-danger-border)] bg-[var(--color-status-danger-bg)] px-3 py-2 text-[12px] text-[var(--color-status-danger)]"
          >
            {validationError ?? extractErrorMessage(createMutation.error, '创建快照失败')}
          </div>
        )}
      </form>
    </ModalDialog>
  );
}

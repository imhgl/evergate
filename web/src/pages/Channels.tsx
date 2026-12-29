import { useEffect, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { arrayMove } from '@dnd-kit/sortable'
import { AlertTriangle, ChevronDown, ChevronRight, CopyPlus, Pencil, Plug, Plus, RefreshCw, Search, Trash2 } from 'lucide-react'
import {
  useChannels,
  useDeleteChannel,
  useDeleteKey,
  useReorderChannels,
  useSyncChannelCatalog,
  useTestChannel,
  useToggleChannel,
} from '../api/hooks'
import {
  Badge,
  Button,
  Card,
  ConfirmDialog,
  ContentSwap,
  Empty,
  IconButton,
  Input,
  LoadError,
  PageHeader,
  SegmentedControl,
  SkeletonRows,
  StatusBadge,
  Switch,
  Tooltip,
} from '../components/ui'
import { TimeText } from '../components/ui-ext'
import { DataTable, DataTableColumnToggle, type DataTableColumn } from '../components/ui-ext'
import { notify } from '../components/Toaster'
import ChannelKeysPanel from '../components/ChannelKeysPanel'
import type { Channel, ChannelCatalogDiff, TestResult } from '../api/types'
import type { ColumnVisibilityState } from '@tanstack/react-table'
import { PROTOCOL_LABELS, type BindableProtocol } from '../lib/channelPresets'
import { channelStateTone, fmtInt, fmtMs, fmtTime, stateLabel, statusRank } from '../lib/format'
import { usePageTitle } from '../lib/usePageTitle'
import { t, tf } from '../lib/i18n'
import TestAllPanel from '../components/TestAllPanel'
import { ChannelForm, protocolBadgeTone } from './ChannelForm'

export default function Channels() {
  usePageTitle(t('page.channels.title'))
  const channels = useChannels()
  const delChannel = useDeleteChannel()
  const delKey = useDeleteKey()
  const [editing, setEditing] = useState<Channel | 'new' | null>(null)
  const [cloneSource, setCloneSource] = useState<Channel | null>(null)
  const [searchParams, setSearchParams] = useSearchParams()
  const statusFilter = searchParams.get('status') ?? ''
  const searchText = searchParams.get('q') ?? ''
  const focusChannelRaw = searchParams.get('channel')
  const focusChannelId = focusChannelRaw ? Number(focusChannelRaw) : null
  const [expanded, setExpanded] = useState<number | null>(() =>
    focusChannelId && Number.isInteger(focusChannelId) ? focusChannelId : null,
  )
  const [deleteTarget, setDeleteTarget] = useState<Channel | null>(null)
  const [deleteKeyTarget, setDeleteKeyTarget] = useState<{ id: number; channelId: number; label: string } | null>(null)
  const [showTestAll, setShowTestAll] = useState(false)

  const updateParam = (key: string, value: string | null) => {
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev)
        if (!value) next.delete(key)
        else next.set(key, value)
        return next
      },
      { replace: true },
    )
  }

  // 来自日志详情 / 概览下钻带 ?channel=<id> 时自动展开对应渠道的密钥与熔断详情
  useEffect(() => {
    if (focusChannelId && Number.isInteger(focusChannelId)) {
      setExpanded(focusChannelId)
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev)
          next.delete('channel')
          return next
        },
        { replace: true },
      )
    }
  }, [focusChannelId, setSearchParams])
  const toggle = useToggleChannel()
  const test = useTestChannel()
  const syncCatalog = useSyncChannelCatalog()
  // 每个渠道记住最近一次手动测试结果（单个 mutation 实例按 id 归档），不同行互不覆盖
  const [testResults, setTestResults] = useState<Record<number, TestResult>>({})
  const [columnVisibility, setColumnVisibility] = useState<ColumnVisibilityState>({})
  const columns: DataTableColumn<Channel>[] = [
    {
      id: 'expand',
      header: '',
      headerClassName: 'w-8',
      cell: (c) => (
        <IconButton
          label={expanded === c.id ? t('channels.collapseKeys') : t('channels.expandKeys')}
          onClick={() => setExpanded(expanded === c.id ? null : c.id)}
        >
          {expanded === c.id ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
        </IconButton>
      ),
    },
    {
      id: 'name',
      header: t('table.name'),
      className: 'max-w-[156px] font-medium',
      sortKey: (c) => c.name,
      cell: (c) => (
        <span className="block truncate" title={c.name}>
          {c.name}
        </span>
      ),
    },
    {
      id: 'status',
      header: t('table.status'),
      sortKey: (c) => statusRank(c.status),
      cell: (c) => {
        // 从未探测过的新渠道不能显示"正常"：状态列只反映健康度，探测前如实标注"未探测"
        const untested = !c.last_probe_at && c.status === 'active'
        const result = testResults[c.id]
        return (
          <div className="flex flex-col items-start gap-1">
            <StatusBadge tone={untested ? 'neutral' : channelStateTone(c.status)}>
              <span title={c.last_probe_error || undefined}>{untested ? t('common.notProbed') : stateLabel(c.status)}</span>
            </StatusBadge>
            {result && (
              <Badge
                compact
                tone={result.result === 'success' ? 'success' : result.result === 'inconclusive' ? 'neutral' : 'danger'}
                className="cursor-help"
                title={result.error || result.error_type || undefined}
              >
                {result.result === 'success'
                  ? tf('channels.test.success', { ms: result.latency_ms })
                  : result.result === 'inconclusive'
                    ? t('channels.test.inconclusive')
                    : t('channels.test.failed')}
              </Badge>
            )}
          </div>
        )
      },
    },
    {
      id: 'type',
      header: t('table.type'),
      className: 'hidden min-[1120px]:table-cell',
      hideable: true,
      sortKey: (c) => c.type,
      cell: (c) => <ChannelProtocolCell channel={c} />,
    },
    {
      id: 'priority',
      header: t('table.priority'),
      className: 'hidden min-[1180px]:table-cell',
      hideable: true,
      sortKey: (c) => c.priority,
      cell: (c) => c.priority,
    },
    // 权重只在同优先级多渠道间分流时才有意义；11 列在英文 1440 下最小内容宽已超出容器 21px，故放到 1500 起显示（列开关仍可手动打开）
    {
      id: 'weight',
      header: t('table.weight'),
      className: 'hidden min-[1500px]:table-cell',
      hideable: true,
      sortKey: (c) => c.weight,
      cell: (c) => c.weight,
    },
    {
      id: 'models',
      header: t('table.model'),
      sortKey: (c) => (c.models || []).length,
      cell: (c) => {
        const drift = catalogDrift(c.catalog_diff)
        return (
          <div>
            {(c.models || []).length}
            {drift && (
              <Tooltip side="top" content={<CatalogDriftDetail diff={c.catalog_diff} />}>
                <Badge compact tone="warning" className="mt-1 cursor-help">
                  <AlertTriangle size={11} /> {driftLabel(drift)}
                </Badge>
              </Tooltip>
            )}
          </div>
        )
      },
    },
    {
      id: 'keys',
      header: t('table.keys'),
      sortKey: (c) => c.available_key_count,
      cell: (c) => (
        <>
          <span className="font-medium">{c.available_key_count}</span>
          <span className="text-subtle"> / {c.key_count}</span>
        </>
      ),
    },
    {
      id: 'lastProbe',
      header: t('table.lastProbe'),
      className: 'hidden max-w-44 min-[1360px]:table-cell',
      hideable: true,
      sortKey: (c) => c.last_probe_at ?? '',
      cell: (c) => (
        <div className="text-xs text-muted-foreground">
          {c.last_probe_at ? (
            <>
              <TimeText iso={c.last_probe_at} /> · {fmtMs(c.last_probe_latency_ms)}
            </>
          ) : (
            t('common.notProbed')
          )}
          {c.last_probe_error && (
            <div className="truncate text-xs text-subtle" title={c.last_probe_error} data-upstream="true">
              {c.last_probe_error}
            </div>
          )}
        </div>
      ),
    },
    {
      id: 'enabled',
      header: t('table.enabled'),
      cell: (c) => (
        <Switch
          checked={c.enabled}
          disabled={toggle.isPending && toggle.variables?.id === c.id}
          onChange={(enabled) => toggle.mutate({ id: c.id, enabled })}
          label={tf('channels.enableAria', { name: c.name })}
        />
      ),
    },
    {
      id: 'actions',
      header: <span className="block pr-2.5 text-right">{t('table.actions')}</span>,
      headerClassName: 'w-40',
      cell: (c) => (
        <div className="flex justify-end gap-1 whitespace-nowrap">
          <IconButton
            variant="outline"
            label={tf('channels.testAria', { name: c.name })}
            loading={test.isPending && test.variables === c.id}
            onClick={() => test.mutate(c.id, { onSuccess: (result) => setTestResults((prev) => ({ ...prev, [c.id]: result })) })}
          >
            <Plug size={13} />
          </IconButton>
          <IconButton
            variant="outline"
            label={tf('channels.catalog.syncAria', { name: c.name })}
            loading={syncCatalog.isPending && syncCatalog.variables === c.id}
            onClick={() =>
              syncCatalog.mutate(c.id, {
                onSuccess: ({ catalog_diff }) => {
                  const d = catalogDrift(catalog_diff)
                  if (!d) notify.success(t('channels.catalog.upToDate'))
                  else notify.info(tf('channels.catalog.synced', { added: d.added, removed: d.removed }))
                },
              })
            }
          >
            <RefreshCw size={13} />
          </IconButton>
          <IconButton label={tf('channels.cloneAria', { name: c.name })} onClick={() => setCloneSource(c)}>
            <CopyPlus size={13} />
          </IconButton>
          <IconButton label={tf('channels.editAria', { name: c.name })} onClick={() => setEditing(c)}>
            <Pencil size={13} />
          </IconButton>
          <IconButton label={tf('channels.deleteAria', { name: c.name })} danger onClick={() => setDeleteTarget(c)}>
            <Trash2 size={13} />
          </IconButton>
        </div>
      ),
    },
  ]

  // 列表按优先级排（越小越优先），同优先级再看状态；这样拖拽手柄的位置就对应调度顺序
  const allItems = [...(channels.data?.items ?? [])].sort(
    (a, b) => a.priority - b.priority || statusRank(a.status) - statusRank(b.status) || a.id - b.id,
  )
  const query = searchText.trim().toLowerCase()
  const isFiltered = Boolean(statusFilter || query)
  const items = allItems.filter((ch) => {
    if (statusFilter === 'abnormal' && ch.status === 'active') return false
    if (statusFilter === 'disabled' && ch.enabled) return false
    if (query) {
      const hay = `${ch.name} ${ch.base_url} ${(ch.models || []).join(' ')}`.toLowerCase()
      if (!hay.includes(query)) return false
    }
    return true
  })
  const reorder = useReorderChannels()

  return (
    <div className="eg-page-stack">
      <PageHeader
        title={t('page.channels.title')}
        description={t('page.channels.desc')}
        actions={
          <>
            <DataTableColumnToggle
              columns={columns}
              visibility={columnVisibility}
              onChange={setColumnVisibility}
              label={t('table.columns')}
            />
            {/* 与「新建渠道」同尺寸：同一操作行里的按钮高度必须一致 */}
            <Button variant={showTestAll ? 'default' : 'outline'} onClick={() => setShowTestAll((v) => !v)} aria-pressed={showTestAll}>
              <Plug size={14} /> {t('common.testAll')}
            </Button>
            <Button onClick={() => setEditing('new')}>
              <Plus size={15} /> {t('page.channels.create')}
            </Button>
          </>
        }
      />
      {showTestAll && <TestAllPanel />}

      {allItems.length > 0 && (
        <div className="flex flex-wrap items-center justify-between gap-3">
          <SegmentedControl
            label={t('table.status')}
            value={statusFilter}
            onChange={(next) => updateParam('status', next || null)}
            options={[
              { value: '', label: `${t('channels.filter.all')} (${allItems.length})` },
              {
                value: 'abnormal',
                label: `${t('channels.filter.abnormal')} (${allItems.filter((c) => c.status !== 'active').length})`,
              },
              {
                value: 'disabled',
                label: `${t('channels.filter.disabled')} (${allItems.filter((c) => !c.enabled).length})`,
              },
            ]}
          />
          <div className="relative w-full sm:w-64">
            <Search size={14} className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-subtle" aria-hidden="true" />
            <Input
              value={searchText}
              onChange={(e) => updateParam('q', e.target.value || null)}
              placeholder={t('channels.filter.searchPlaceholder')}
              aria-label={t('channels.filter.searchPlaceholder')}
              className="pl-8"
            />
          </div>
        </div>
      )}

      <Card>
        <ContentSwap loading={channels.isPending} skeleton={<SkeletonRows rows={4} className="eg-card-fluid" />}>
          {channels.isError ? (
            <LoadError error={channels.error} onRetry={() => void channels.refetch()} />
          ) : channels.data?.items.length === 0 ? (
            <Empty
              icon={<Plug size={36} />}
              title={t('empty.channels.title')}
              hint={t('empty.channels.hint')}
              action={
                <Button size="sm" onClick={() => setEditing('new')}>
                  <Plus size={14} /> {t('page.channels.create')}
                </Button>
              }
            />
          ) : items.length === 0 ? (
            <Empty
              icon={<Search size={32} />}
              title={t('channels.filter.emptyHint')}
              action={
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => {
                    updateParam('status', null)
                    updateParam('q', null)
                  }}
                >
                  {t('channels.filter.reset')}
                </Button>
              }
            />
          ) : (
            <DataTable
              columns={columns}
              rows={items}
              rowKey={(c) => c.id}
              minWidth={720}
              className="lg:min-w-0"
              columnVisibility={columnVisibility}
              onColumnVisibilityChange={setColumnVisibility}
              sortable={
                isFiltered
                  ? undefined
                  : {
                      onReorder: (from, to) => reorder.mutate(arrayMove(items, from, to).map((channel) => channel.id)),
                      label: t('channels.reorder.handleAria'),
                      hint: t('channels.reorder.hint'),
                    }
              }
            />
          )}
        </ContentSwap>
      </Card>

      {expanded != null && (
        <ChannelKeysPanel channelId={expanded} onDeleteKey={(id, label) => setDeleteKeyTarget({ id, channelId: expanded, label })} />
      )}
      {(editing || cloneSource) && (
        <ChannelForm
          channel={editing && editing !== 'new' ? editing : null}
          cloneFrom={cloneSource}
          onClose={() => {
            setEditing(null)
            setCloneSource(null)
          }}
        />
      )}

      <ConfirmDialog
        open={deleteTarget != null}
        title={t('channels.delete.title')}
        danger
        confirmText={t('channels.delete.title')}
        loading={delChannel.isPending}
        message={tf('channels.delete.message', { name: deleteTarget?.name ?? '' })}
        onConfirm={() =>
          deleteTarget &&
          delChannel.mutate(deleteTarget.id, {
            onSuccess: () => {
              if (expanded === deleteTarget.id) setExpanded(null)
              notify.success(tf('toast.channel.deleted', { name: deleteTarget.name }))
              setDeleteTarget(null)
            },
          })
        }
        onCancel={() => setDeleteTarget(null)}
      />
      <ConfirmDialog
        open={deleteKeyTarget != null}
        title={t('channels.deleteKey.title')}
        danger
        confirmText={t('channels.deleteKey.confirm')}
        loading={delKey.isPending}
        message={tf('channels.deleteKey.message', { label: deleteKeyTarget?.label ?? '' })}
        onConfirm={() =>
          deleteKeyTarget &&
          delKey.mutate(
            { id: deleteKeyTarget.id, channelId: deleteKeyTarget.channelId },
            {
              onSuccess: () => {
                notify.success(t('toast.key.deleted'))
                setDeleteKeyTarget(null)
              },
            },
          )
        }
        onCancel={() => setDeleteKeyTarget(null)}
      />
    </div>
  )
}

/** 有差异才提示：新增 / 下线任一非零。 */
// 渠道列表类型列：单协议徽标 + 历史多协议标记（T170）
function ChannelProtocolCell({ channel }: { channel: Channel }) {
  const protocol = channelProtocolLabel(channel)
  return (
    <div className="flex flex-col gap-1">
      <span className="inline-block max-w-[96px] truncate text-muted-foreground" title={channel.type}>
        {channel.type}
      </span>
      <div className="flex flex-wrap items-center gap-1 whitespace-nowrap">
        {channel.legacy_multiprotocol ? (
          <>
            <Badge compact tone="warning" title={t('channels.legacy.desc')}>
              {t('channels.legacy.badge')}
            </Badge>
            {channel.supports_anthropic && (
              <Badge compact tone="brand">
                Messages
              </Badge>
            )}
            {channel.supports_responses && (
              <Badge compact tone="info">
                Responses
              </Badge>
            )}
            {channel.supports_gemini && (
              <Badge compact tone="success">
                Gemini
              </Badge>
            )}
          </>
        ) : (
          <Badge compact tone={protocolBadgeTone(protocol)}>
            {t(PROTOCOL_LABELS[protocol])}
          </Badge>
        )}
      </div>
    </div>
  )
}

// 渠道的对外协议：绑定的 protocol 优先；历史渠道按旧能力声明推断（Chat 为兜底）
function channelProtocolLabel(channel: Channel): BindableProtocol {
  if (channel.protocol) return channel.protocol
  if (channel.supports_gemini) return 'gemini'
  if (channel.supports_anthropic) return 'anthropic'
  if (channel.supports_responses) return 'responses'
  return 'chat'
}

function catalogDrift(diff: ChannelCatalogDiff | null | undefined): { added: number; removed: number } | null {
  if (!diff || !diff.checked_at) return null
  const added = (diff.added ?? []).length
  const removed = (diff.removed ?? []).length
  return added + removed > 0 ? { added, removed } : null
}

/** 只显示非零部分：+1、−2 或 +2 / −1。 */
function driftLabel(drift: { added: number; removed: number }): string {
  const parts: string[] = []
  if (drift.added > 0) parts.push(`+${drift.added}`)
  if (drift.removed > 0) parts.push(`−${drift.removed}`)
  return parts.join(' / ')
}

function CatalogDriftDetail({ diff }: { diff: ChannelCatalogDiff | null | undefined }) {
  if (!diff) return null
  const added = diff.added ?? []
  const removed = diff.removed ?? []
  return (
    // 气泡是反转色（.eg-tooltip 统一前景 / 背景字色），层级只用字重与透明度表达，不再写页面侧的 text-foreground-soft / text-subtle
    <div className="max-w-xs space-y-1.5 text-xs">
      <div className="font-semibold">{t('channels.catalog.driftTitle')}</div>
      {added.length > 0 && (
        <div>
          <div className="opacity-70">{tf('channels.catalog.added', { n: added.length })}</div>
          <div className="break-all font-mono text-[11px] opacity-90">{added.join(', ')}</div>
        </div>
      )}
      {removed.length > 0 && (
        <div>
          <div className="opacity-70">{tf('channels.catalog.removed', { n: removed.length })}</div>
          <div className="break-all font-mono text-[11px] opacity-90">{removed.join(', ')}</div>
        </div>
      )}
      <div className="pt-1 opacity-70">
        {tf('channels.catalog.checkedAt', { time: fmtTime(diff.checked_at), count: fmtInt(diff.upstream_count ?? 0) })}
      </div>
      <div className="opacity-70">{t('channels.catalog.hint')}</div>
    </div>
  )
}

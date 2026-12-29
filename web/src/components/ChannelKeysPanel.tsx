import { useEffect, useRef, useState } from 'react'
import { KeyRound, Trash2 } from 'lucide-react'
import { useBatchAddKeys, useChannel, useUpdateKey } from '../api/hooks'
import type { ChannelDetail } from '../api/types'
import { Button, Card, Empty, ErrorText, IconButton, SkeletonRows, StatusBadge, Switch, Textarea } from './ui'
import { DataTable, type DataTableColumn, NumberField } from './ui-ext'
import { notify } from './Toaster'
import ModelBreakerChips from './ModelBreakerChips'
import { channelStateTone, formatRemainingSeconds, keyImportMessage, stateLabel } from '../lib/format'
import { t, tf } from '../lib/i18n'
import { errorMessage } from '../lib/errors'
import { upstreamLabel } from '../lib/upstream'

// 渠道详情：key 管理（gpt-load GroupCredentialsTab 模式：展开行 + 批量导入 + 状态徽标）
export default function ChannelKeysPanel({
  channelId,
  onDeleteKey,
}: {
  channelId: number
  onDeleteKey: (id: number, label: string) => void
}) {
  const detail = useChannel(channelId)
  const addKeys = useBatchAddKeys()
  const updateKey = useUpdateKey()
  const [keysText, setKeysText] = useState('')
  type ChannelKey = ChannelDetail['keys'][number]
  const columns: DataTableColumn<ChannelKey>[] = [
    { id: 'index', header: '#', cell: (_k, i) => <span className="text-subtle">{i + 1}</span> },
    {
      id: 'state',
      header: t('table.status'),
      // 冷却到期后状态要等下次调度才切回，这里按实时剩余时间判断：已到期就按"正常"展示
      cell: (k) => {
        const shownState = k.state === 'cooldown' && k.cooldown_remaining_sec <= 0 ? 'active' : k.state
        return <StatusBadge tone={channelStateTone(shownState)}>{stateLabel(shownState)}</StatusBadge>
      },
    },
    { id: 'weight', header: t('table.weight'), sortKey: (k) => k.weight, cell: (k) => k.weight },
    {
      id: 'fails',
      header: t('table.consecutiveFails'),
      sortKey: (k) => k.consecutive_fails,
      cell: (k) => <span className={k.consecutive_fails > 0 ? 'text-warning-text font-medium' : ''}>{k.consecutive_fails}</span>,
    },
    {
      id: 'level',
      header: t('table.backoffLevel'),
      className: 'hidden min-[1180px]:table-cell',
      sortKey: (k) => k.level,
      cell: (k) => `L${k.level}`,
    },
    {
      id: 'cooldown',
      header: t('table.cooldownRemaining'),
      sortKey: (k) => k.cooldown_remaining_sec,
      cell: (k) =>
        k.state === 'cooldown' && k.cooldown_remaining_sec > 0 ? (
          <span className="text-warning-text">{formatRemainingSeconds(k.cooldown_remaining_sec)}</span>
        ) : (
          '—'
        ),
    },
    {
      id: 'counts',
      header: t('table.successFail'),
      className: 'hidden text-xs text-muted-foreground min-[1220px]:table-cell',
      cell: (k) => `${k.success_count}/${k.fail_count}`,
    },
    {
      id: 'rpm',
      header: t('channels.keys.rpm'),
      className: 'hidden min-[1260px]:table-cell',
      cell: (k, i) => (
        <KeyRpmInput
          value={k.rpm_limit}
          disabled={updateKey.isPending && updateKey.variables?.id === k.id}
          label={tf('channels.keys.rpmAria', { n: i + 1 })}
          onCommit={(rpm_limit) => updateKey.mutate({ id: k.id, rpm_limit })}
        />
      ),
    },
    {
      id: 'lastError',
      header: t('table.lastError'),
      className: 'hidden max-w-48 text-xs text-subtle min-[1360px]:table-cell',
      cell: (k) => (
        <span className="block truncate" title={k.last_error}>
          {upstreamLabel(k.last_error) || '—'}
        </span>
      ),
    },
    {
      id: 'enabled',
      header: t('table.enabled'),
      cell: (k, i) => (
        <Switch
          checked={k.enabled}
          disabled={updateKey.isPending && updateKey.variables?.id === k.id}
          onChange={(enabled) => updateKey.mutate({ id: k.id, enabled })}
          label={tf('channels.enableKeyAria', { n: i + 1 })}
        />
      ),
    },
    {
      id: 'actions',
      header: <span className="block pr-2.5 text-right">{t('table.actions')}</span>,
      headerClassName: 'w-16',
      cell: (k, i) => (
        <div className="flex justify-end">
          <IconButton
            label={tf('channels.deleteKeyAria', { n: i + 1 })}
            danger
            onClick={() => onDeleteKey(k.id, tf('channels.deleteKeyLabel', { n: i + 1 }))}
          >
            <Trash2 size={13} />
          </IconButton>
        </div>
      ),
    },
  ]

  if (detail.isPending)
    return (
      <Card className="eg-card-fluid">
        <SkeletonRows rows={3} />
      </Card>
    )
  if (detail.isError)
    return (
      <Card className="p-4">
        <ErrorText>{errorMessage(detail.error)}</ErrorText>
      </Card>
    )

  return (
    <Card className="eg-expand-in">
      <h3 className="mb-3 text-sm font-semibold">{tf('channels.keys.title', { name: detail.data.channel.name })}</h3>
      <ModelBreakerChips breakers={detail.data.breakers ?? []} />
      {detail.data.keys.length === 0 ? (
        <Empty icon={<KeyRound size={20} />} title={t('channels.keys.emptyTitle')} hint={t('channels.keys.emptyHint')} />
      ) : (
        <DataTable columns={columns} rows={detail.data.keys} rowKey={(k) => k.id} minWidth={700} className="lg:min-w-0" />
      )}
      <div className="mt-4 rounded-lg border border-dashed border-line-strong p-3">
        <div className="mb-2 text-xs font-medium text-muted-foreground">{t('channels.import.title')}</div>
        <Textarea rows={3} value={keysText} onChange={(e) => setKeysText(e.target.value)} placeholder={'sk-xxxxxxx\nsk-yyyyyyy'} />
        <div className="mt-2 flex items-center gap-3">
          <Button
            size="sm"
            loading={addKeys.isPending}
            disabled={!keysText.trim()}
            onClick={() =>
              addKeys.mutate(
                { channelId, keys: keysText },
                {
                  onSuccess: (resp) => {
                    const result = keyImportMessage(resp)
                    notify[result.tone](result.text)
                    setKeysText('')
                  },
                },
              )
            }
          >
            {t('channels.import.button')}
          </Button>
        </div>
      </div>
    </Card>
  )
}

/** key 的每分钟请求上限：失焦或回车提交，0 表示不限。 */
function KeyRpmInput({
  value,
  disabled,
  label,
  onCommit,
}: {
  value: number
  disabled: boolean
  label: string
  onCommit: (value: number) => void
}) {
  // React Aria 在失焦 / 回车时先夹取并回调 onChange，再轮到这里的 onBlur / onKeyDown，所以用 ref 读最新草稿
  const draftRef = useRef<number | null>(value)
  const [draft, setDraft] = useState<number | null>(value)
  // 回车提交后失焦会立刻再触发一次 commit：同一值在极短时间内只提交一次，失败后仍可重试
  const lastSentAt = useRef(0)
  useEffect(() => {
    draftRef.current = value
    setDraft(value)
  }, [value])
  const commit = () => {
    const next = draftRef.current
    if (next == null || next === value) {
      draftRef.current = value
      setDraft(value)
      return
    }
    if (Date.now() - lastSentAt.current < 400) return
    lastSentAt.current = Date.now()
    onCommit(next)
  }
  return (
    <NumberField
      size="sm"
      hideStepper
      className="w-20"
      value={draft}
      disabled={disabled}
      aria-label={label}
      minValue={0}
      step={1}
      placeholder="0"
      onChange={(next) => {
        draftRef.current = next
        setDraft(next)
      }}
      onBlur={commit}
      onKeyDown={(event) => {
        if (event.key === 'Enter') {
          event.preventDefault()
          commit()
        }
      }}
    />
  )
}

import { useMemo, useState } from 'react'
import { Play } from 'lucide-react'
import { useModelCatalog, useSimulateRouting, useTokens } from '../api/hooks'
import type { SimulatedCandidate, SimulatedStep } from '../api/types'
import { Alert, Badge, Button, Card, Field, Input, Select, StatusBadge } from './ui'
import { DataTable, type DataTableColumn } from './ui-ext'
import { errorMessage } from '../lib/errors'
import { t, tf, type MessageKey } from '../lib/i18n'

const PROTOCOLS = [
  { value: 'chat', labelKey: 'channels.protocol.chat' as MessageKey },
  { value: 'responses', labelKey: 'channels.protocol.responses' as MessageKey },
  { value: 'anthropic', labelKey: 'channels.protocol.anthropic' as MessageKey },
  { value: 'gemini', labelKey: 'channels.protocol.gemini' as MessageKey },
]

function reasonLabel(reason: string): string {
  if (reason === 'budget_threshold') return t('routing.simulate.reasonBudget')
  if (reason === 'channel_exhausted') return t('routing.simulate.reasonExhausted')
  return t('routing.simulate.reasonPrimary')
}

function sourceLabel(source: string): string {
  if (source === 'alias') return t('routing.simulate.sourceAlias')
  if (source === 'channel') return t('routing.simulate.sourceChannel')
  return t('routing.simulate.sourceNone')
}

/** 路由策略 Dry-run 模拟器：按当前配置与熔断/key 状态只读推演路由命中顺序，不向任何上游发请求。 */
export default function RoutingSimulator() {
  const catalog = useModelCatalog()
  const tokens = useTokens()
  const simulate = useSimulateRouting()
  const [protocol, setProtocol] = useState('chat')
  const [model, setModel] = useState('')
  const [tokenId, setTokenId] = useState('')

  const catalogModels = useMemo(() => (catalog.data?.items ?? []).map((item) => item.model), [catalog.data])
  const effectiveModel = model || catalogModels[0] || ''

  const run = () => {
    const trimmed = effectiveModel.trim()
    if (!trimmed) return
    simulate.mutate({
      protocol,
      model: trimmed,
      token_id: tokenId ? Number(tokenId) : undefined,
    })
  }

  const columns: DataTableColumn<SimulatedCandidate>[] = [
    {
      id: 'channel',
      header: t('table.channel'),
      cell: (row) => (
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="font-medium">{row.channel_name}</span>
          <Badge compact tone={row.bridged ? 'warning' : 'info'}>
            {row.bridged ? t('routing.simulate.bridged') : t('routing.simulate.native')}
          </Badge>
        </div>
      ),
    },
    {
      id: 'upstream',
      header: t('aliases.binding.upstream'),
      cell: (row) => <code className="font-mono text-xs">{row.upstream_model}</code>,
    },
    { id: 'priority', header: t('aliases.binding.priority'), cell: (row) => row.priority, className: 'text-right tabular-nums' },
    { id: 'weight', header: t('aliases.binding.weight'), cell: (row) => row.weight, className: 'text-right tabular-nums' },
    {
      id: 'keys',
      header: t('table.keys'),
      cell: (row) => (
        <span className="tabular-nums text-xs">
          {row.available_keys} / {row.total_keys}
        </span>
      ),
    },
    {
      id: 'state',
      header: t('table.status'),
      cell: (row) => (
        <div className="flex flex-wrap items-center gap-1.5">
          <StatusBadge tone={row.routable ? 'success' : 'danger'}>
            {row.routable ? t('routing.simulate.routable') : t('routing.simulate.unavailable')}
          </StatusBadge>
          {row.breaker_state !== 'active' && (
            <Badge compact tone="warning">
              {row.breaker_state}
            </Badge>
          )}
        </div>
      ),
    },
  ]

  const result = simulate.data

  return (
    <Card className="space-y-4">
      <div>
        <h2 className="text-sm font-semibold text-foreground">{t('routing.simulate.title')}</h2>
        <p className="mt-1 text-xs text-muted-foreground">{t('routing.simulate.desc')}</p>
      </div>

      <div className="grid grid-cols-1 gap-3 md:grid-cols-4">
        <Field label={t('routing.simulate.protocol')}>
          <Select value={protocol} onValueChange={setProtocol} options={PROTOCOLS.map((p) => ({ value: p.value, label: t(p.labelKey) }))} />
        </Field>
        <Field label={t('routing.simulate.model')}>
          <Input
            value={effectiveModel}
            onChange={(e) => setModel(e.target.value)}
            placeholder={t('routing.simulate.modelPlaceholder')}
            list="routing-simulate-models"
          />
          <datalist id="routing-simulate-models">
            {catalogModels.map((m) => (
              <option key={m} value={m} />
            ))}
          </datalist>
        </Field>
        <Field label={t('routing.simulate.token')}>
          <Select
            value={tokenId}
            onValueChange={setTokenId}
            options={[
              { value: '', label: t('routing.simulate.tokenAny') },
              ...(tokens.data?.items ?? []).map((tok) => ({ value: String(tok.id), label: tok.name })),
            ]}
          />
        </Field>
        <div className="flex items-end">
          <Button type="button" className="w-full" loading={simulate.isPending} disabled={!effectiveModel.trim()} onClick={run}>
            <Play size={14} /> {t('routing.simulate.run')}
          </Button>
        </div>
      </div>

      {simulate.isError && <Alert tone="danger">{errorMessage(simulate.error)}</Alert>}

      {result && (
        <div className="space-y-3">
          {result.blocked_reason ? (
            <Alert tone="danger">{tf('routing.simulate.blocked', { reason: result.blocked_reason })}</Alert>
          ) : result.will_route ? (
            <Alert tone="info">{tf('routing.simulate.willRoute', { target: result.primary_target ?? '' })}</Alert>
          ) : (
            <Alert tone="warning">{t('routing.simulate.noCandidate')}</Alert>
          )}

          {result.steps.map((step: SimulatedStep, idx: number) => (
            <div key={`${step.model}-${idx}`} className="space-y-2 rounded-lg border border-line p-3">
              <div className="flex flex-wrap items-center gap-2">
                <code className="font-mono text-xs font-semibold text-foreground">{step.model}</code>
                <Badge compact tone="neutral">
                  {reasonLabel(step.reason)}
                </Badge>
                <Badge compact tone={step.source === 'alias' ? 'brand' : step.source === 'channel' ? 'info' : 'neutral'}>
                  {sourceLabel(step.source)}
                </Badge>
                {!step.allowed && (
                  <Badge compact tone="danger">
                    {t('routing.simulate.tokenDenied')}
                  </Badge>
                )}
              </div>
              {step.candidates.length > 0 ? (
                <DataTable
                  columns={columns}
                  rows={step.candidates}
                  rowKey={(row, i) => `${row.channel_id}:${row.upstream_model}:${i}`}
                  minWidth={560}
                />
              ) : (
                <div className="text-xs text-subtle">{t('routing.simulate.noCandidate')}</div>
              )}
            </div>
          ))}
        </div>
      )}
    </Card>
  )
}

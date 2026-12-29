import { useMemo, useState } from 'react'
import { useModelCatalog } from '../api/hooks'
import { CopyButton, Field, Input, Select } from './ui'
import { TokenVerify } from './TokenVerify'
import {
  CLIENT_PRESETS,
  DEFAULT_CLIENT_PRESET,
  MODEL_PLACEHOLDER,
  clientConfigSnippet,
  modelListSnippets,
  verifyProtocolOf,
  type ClientPreset,
} from '../lib/clipboard'
import { currentBasePath } from '../lib/runtime'
import { t } from '../lib/i18n'

const TOKEN_PLACEHOLDER = '<YOUR_TOKEN>'

/**
 * 公共客户端接入配置生成器：同时服务「新建令牌成功弹窗」与常驻「客户端接入向导」抽屉。
 * 传入 fixedApiKey 时直接代入明文并激活验证；未传入时展示本地粘贴输入框（永不落库/不上传管理台）。
 */
export function ClientSetupGuide({ fixedApiKey }: { fixedApiKey?: string }) {
  const [client, setClient] = useState<ClientPreset>(DEFAULT_CLIENT_PRESET)
  const [selectedModel, setSelectedModel] = useState('')
  const [localToken, setLocalToken] = useState('')
  const catalog = useModelCatalog()

  const baseURL = `${window.location.origin}${currentBasePath() || ''}/v1`
  const protocol = verifyProtocolOf(client)
  const availableModels = useMemo(() => {
    const items = catalog.data?.items ?? []
    return items.filter((item) => !item.protocols || item.protocols.includes(protocol)).map((item) => item.model)
  }, [catalog.data, protocol])

  const effectiveModel = selectedModel && availableModels.includes(selectedModel) ? selectedModel : MODEL_PLACEHOLDER
  const activeKey = (fixedApiKey ?? localToken).trim()
  const snippetKey = activeKey || TOKEN_PLACEHOLDER
  const snippet = clientConfigSnippet(client, snippetKey, baseURL, effectiveModel)
  const modelsSnippet = modelListSnippets(baseURL)

  return (
    <div className="space-y-[var(--eg-control-gap)]">
      {!fixedApiKey && (
        <Field label={t('tokens.guide.tokenInput')}>
          <Input
            type="password"
            value={localToken}
            onChange={(e) => setLocalToken(e.target.value)}
            placeholder={t('tokens.guide.tokenPlaceholder')}
            autoComplete="off"
            className="font-mono text-xs"
          />
        </Field>
      )}
      <div>
        <div className="mb-1.5 flex items-center justify-between text-xs font-medium text-foreground-soft">
          <span>{t('tokens.created.snippet')}</span>
        </div>
        <div className="mb-2 grid grid-cols-1 gap-2 sm:grid-cols-2">
          <Select
            aria-label={t('tokens.created.client')}
            value={client}
            onValueChange={(next) => setClient(next as ClientPreset)}
            options={CLIENT_PRESETS.map((preset) => ({ value: preset.id, label: t(preset.labelKey) }))}
          />
          <Select
            aria-label={t('tokens.guide.model')}
            value={selectedModel && availableModels.includes(selectedModel) ? selectedModel : ''}
            onValueChange={setSelectedModel}
            options={[{ value: '', label: t('tokens.guide.modelPlaceholder') }, ...availableModels.map((m) => ({ value: m, label: m }))]}
          />
        </div>
        <div className="relative rounded-lg border border-line bg-surface-soft p-3 pr-12">
          <pre className="whitespace-pre-wrap break-all font-mono text-[11px] leading-5 text-foreground-soft">{snippet}</pre>
          <div className="absolute right-2 top-2">
            <CopyButton value={snippet} />
          </div>
        </div>
        <p className="mt-1 text-xs text-muted-foreground">{t('tokens.created.clientHint')}</p>
      </div>
      {activeKey && <TokenVerify apiKey={activeKey} baseURL={baseURL} protocol={protocol} />}
      <div>
        <div className="mb-1.5 flex items-center justify-between text-xs font-medium text-foreground-soft">
          <span>{t('tokens.created.models')}</span>
          <span className="font-normal text-subtle">{t('tokens.created.modelsHint')}</span>
        </div>
        <div className="relative rounded-lg border border-line bg-surface-soft p-3 pr-12">
          <pre className="whitespace-pre-wrap break-all font-mono text-[11px] leading-5 text-foreground-soft">{modelsSnippet}</pre>
          <div className="absolute right-2 top-2">
            <CopyButton value={modelsSnippet} />
          </div>
        </div>
      </div>
    </div>
  )
}

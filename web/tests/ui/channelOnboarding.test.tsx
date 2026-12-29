import userEvent from '@testing-library/user-event'
import { render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { NuqsAdapter } from 'nuqs/adapters/react-router'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'
import Channels from '../../src/pages/Channels'
import { t, tf } from '../../src/lib/i18n'

const existingChannel = {
  id: 1,
  name: 'openai-main',
  preset_id: 'openai',
  type: 'openai',
  protocol: 'chat',
  base_url: 'https://api.openai.com/v1',
  responses_base_url: '',
  messages_base_url: '',
  messages_path: '',
  supports_responses: false,
  supports_anthropic: false,
  supports_gemini: false,
  enabled: true,
  status: 'active',
  priority: 0,
  weight: 1,
  models: ['gpt-4o'],
  model_mapping: null,
  key_count: 1,
  available_key_count: 1,
  last_probe_at: null,
  last_probe_result: '',
  last_probe_status_code: 0,
  last_probe_latency_ms: 0,
  last_probe_error_type: '',
  last_probe_error: '',
  next_probe_at: null,
  timeout_config: null,
  created_at: '2026-12-29T00:00:00Z',
  updated_at: '2026-12-29T00:00:00Z',
}

vi.mock('../../src/api/hooks', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../src/api/hooks')>()
  return {
    ...actual,
    useChannels: () => ({ data: { items: [existingChannel] }, isPending: false, isError: false, error: null }),
    useTokens: () => ({ data: { items: [] }, isPending: false }),
    useModelAliases: () => ({ data: { items: [] }, isPending: false }),
  }
})

function renderChannels() {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <NuqsAdapter>
          <Channels />
        </NuqsAdapter>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('T226 渠道冷启动与多协议提效', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('新建渠道粘贴 key 后可直接拉取上游模型目录并保留 preset_id 自定义名称', async () => {
    const user = userEvent.setup()
    const calls: { url: string; body: Record<string, unknown> }[] = []
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string, init?: RequestInit) => {
        const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : {}
        calls.push({ url, body })
        if (url.endsWith('/admin/api/channels/models/preview-draft')) {
          return {
            ok: true,
            status: 200,
            json: async () => ({
              ok: true,
              data: {
                items: [{ public_model: 'gpt-4o', upstream_model: 'gpt-4o' }],
                protocol: 'openai-compatible',
                pages: 1,
                truncated: false,
              },
            }),
          } as Response
        }
        return {
          ok: true,
          status: 200,
          json: async () => ({ ok: true, data: { id: 10, name: body.name ?? 'work-openai', added: 1 } }),
        } as Response
      }),
    )

    renderChannels()
    await user.click(screen.getAllByRole('button', { name: t('page.channels.create') })[0])
    const dialog = await screen.findByRole('dialog')

    // 未填 key 时拉取按钮禁用；粘贴 key 后立即可用（Tooltip 撤掉包裹层后会重新挂载按钮，需重新查询）
    expect((within(dialog).getByRole('button', { name: t('channels.form.fetch') }) as HTMLButtonElement).disabled).toBe(true)

    await user.type(within(dialog).getByLabelText(t('channels.form.keys')), 'sk-draft-test')
    const enabledFetchBtn = within(dialog).getByRole('button', { name: t('channels.form.fetch') }) as HTMLButtonElement
    expect(enabledFetchBtn.disabled).toBe(false)

    await user.click(enabledFetchBtn)
    await waitFor(() => expect(calls.some((c) => c.url.endsWith('/admin/api/channels/models/preview-draft'))).toBe(true))

    // 预设模式可自定义名称且保留 preset_id
    await user.type(within(dialog).getByLabelText(t('channels.form.name')), 'work-openai')
    // 高级区可在预设模式下展开
    await user.click(within(dialog).getByRole('button', { name: t('channels.form.advanced') }))
    expect(within(dialog).getByText(t('channels.form.priority'))).toBeTruthy()

    await user.click(within(dialog).getByRole('button', { name: t('common.save') }))
    await waitFor(() => {
      const createCall = calls.find((c) => c.url.endsWith('/admin/api/channels'))
      expect(createCall?.body).toMatchObject({ name: 'work-openai', preset_id: 'openai', protocol: 'chat' })
    })
  })

  it('新建多协议供应商支持多选协议 profile 批量创建单协议渠道', async () => {
    const user = userEvent.setup()
    const created: Record<string, unknown>[] = []
    let nextId = 20
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string, init?: RequestInit) => {
        const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : {}
        if (url.endsWith('/admin/api/channels')) {
          created.push(body)
          return { ok: true, status: 200, json: async () => ({ ok: true, data: { id: nextId++, name: body.name } }) } as Response
        }
        return { ok: true, status: 200, json: async () => ({ ok: true, data: { added: 1 } }) } as Response
      }),
    )

    renderChannels()
    await user.click(screen.getAllByRole('button', { name: t('page.channels.create') })[0])
    const dialog = await screen.findByRole('dialog')

    // OpenAI 有 Chat 和 Responses 两个 profile，勾选附加 Responses
    const extraCheckbox = within(dialog).getByRole('checkbox')
    await user.click(extraCheckbox)
    await user.type(within(dialog).getByLabelText(t('channels.form.keys')), 'sk-shared')
    await user.click(within(dialog).getByRole('button', { name: t('common.save') }))

    await waitFor(() => expect(created).toHaveLength(2))
    expect(created.map((item) => item.protocol)).toEqual(['chat', 'responses'])
  })

  it('行操作「复制为另一协议」自动切换到同供应商的下一个协议 profile', async () => {
    const user = userEvent.setup()
    renderChannels()
    await user.click(await screen.findByRole('button', { name: tf('channels.cloneAria', { name: 'openai-main' }) }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText(t('channels.form.cloneTitle'))).toBeTruthy()
    expect((within(dialog).getByLabelText(t('channels.form.name')) as HTMLInputElement).value).toBe('openai-main-responses')
  })
})

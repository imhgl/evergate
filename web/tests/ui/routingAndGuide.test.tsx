import userEvent from '@testing-library/user-event'
import { render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { NuqsAdapter } from 'nuqs/adapters/react-router'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'
import Tokens from '../../src/pages/Tokens'
import ModelAliases from '../../src/pages/ModelAliases'
import { t } from '../../src/lib/i18n'

vi.mock('../../src/api/hooks', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../src/api/hooks')>()
  return {
    ...actual,
    useTokens: () => ({ data: { items: [] }, isPending: false, isError: false }),
    useModelAliases: () => ({ data: { items: [] }, isPending: false, isError: false }),
    useModelFallbacks: () => ({ data: { items: [] }, isPending: false, isError: false }),
    useChannels: () => ({ data: { items: [] }, isPending: false, isError: false }),
    useModelCatalog: () => ({
      data: {
        items: [
          { model: 'gpt-4o', protocols: ['chat', 'responses'], channels: [] },
          { model: 'gemini-2.5-pro', protocols: ['gemini'], channels: [] },
        ],
      },
      isPending: false,
    }),
  }
})

function wrap(node: React.ReactElement) {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <NuqsAdapter>{node}</NuqsAdapter>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('T227 客户端接入向导与模型路由模拟', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('令牌页常驻「接入向导」抽屉支持代入真实模型并展示配置片段', async () => {
    const user = userEvent.setup()
    wrap(<Tokens />)
    await user.click(screen.getByRole('button', { name: t('tokens.guide.button') }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toContain('<YOUR_TOKEN>')
    expect(dialog.textContent).toContain('<model>')

    // 粘贴本地令牌即代入片段
    await user.type(screen.getByLabelText(t('tokens.guide.tokenInput')), 'eg-local-demo')
    expect(dialog.textContent).toContain('eg-local-demo')
  })

  it('模型路由页支持切换到「路由模拟」Tab 并执行只读推演', async () => {
    const user = userEvent.setup()
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: string) => {
        if (url.endsWith('/admin/api/routing/simulate')) {
          return {
            ok: true,
            status: 200,
            json: async () => ({
              ok: true,
              data: {
                protocol: 'chat',
                model: 'gpt-4o',
                will_route: true,
                primary_target: 'openai-main / gpt-4o',
                steps: [
                  {
                    model: 'gpt-4o',
                    reason: 'primary',
                    source: 'channel',
                    allowed: true,
                    candidates: [
                      {
                        channel_id: 1,
                        channel_name: 'openai-main',
                        protocol: 'chat',
                        upstream_model: 'gpt-4o',
                        bridged: false,
                        priority: 0,
                        weight: 1,
                        breaker_state: 'active',
                        available_keys: 2,
                        total_keys: 2,
                        routable: true,
                      },
                    ],
                  },
                ],
              },
            }),
          } as Response
        }
        return { ok: true, status: 200, json: async () => ({ ok: true, data: {} }) } as Response
      }),
    )

    wrap(<ModelAliases />)
    await user.click(screen.getByRole('radio', { name: t('routing.tab.simulate') }))
    expect(await screen.findByText(t('routing.simulate.title'))).toBeTruthy()

    await user.click(screen.getByRole('button', { name: t('routing.simulate.run') }))
    await waitFor(() => expect(screen.getByText(/openai-main \/ gpt-4o/)).toBeTruthy())
  })
})

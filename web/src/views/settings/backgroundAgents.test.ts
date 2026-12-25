import { afterEach, describe, expect, it, vi } from 'vitest'
import { getBackgroundAgents, resetBackgroundAgentSession } from '../../api/backgroundAgents'
import { settings } from '../../i18n/pages/settings'

const read = (glob: Record<string, unknown>): string => Object.values(glob)[0] as string
const page = read(import.meta.glob('./BackgroundAgents.vue', { eager: true, query: '?raw', import: 'default' }))
const layout = read(import.meta.glob('./SettingsLayout.vue', { eager: true, query: '?raw', import: 'default' }))
const router = read(import.meta.glob('../../router.routes.ts', { eager: true, query: '?raw', import: 'default' }))

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('Background agents settings page', () => {
  it('is wired into settings navigation and router', () => {
    expect(layout).toContain("to: '/settings/background-agents'")
    expect(layout).toContain("key: 'settings.nav.backgroundAgents'")
    expect(router).toContain("path: 'background-agents'")
    expect(router).toContain('BackgroundAgents.vue')
  })

  it('calls GET /v1/background-agents and POST /v1/background-agents/{kind}/session/reset', async () => {
    const mockFetch = vi.fn().mockImplementation((_url: string, init?: RequestInit) => {
      const method = init?.method ?? 'GET'
      const body =
        method === 'POST'
          ? { version: 1, reset: 1, kind: { kind: 'steward', enabled: true, sessions: [], today: { runs: 0, blocked: 0, input_tokens: 0, output_tokens: 0, total_tokens: 0, cost_usd: 0, usage_runs: 0 }, policy: { max_runs: 20, max_context_ratio: 0.7, max_age_sec: 86400 } } }
          : { version: 1, kinds: [] }
      return Promise.resolve(
        new Response(JSON.stringify(body), {
          status: 200,
          headers: { 'content-type': 'application/json' },
        }),
      )
    })
    vi.stubGlobal('fetch', mockFetch)

    const view = await getBackgroundAgents()
    expect(view.version).toBe(1)
    expect(mockFetch).toHaveBeenCalledWith(
      '/v1/background-agents',
      expect.objectContaining({ headers: expect.any(Object) }),
    )

    const res = await resetBackgroundAgentSession('steward')
    expect(res.reset).toBe(1)
    expect(mockFetch).toHaveBeenCalledWith(
      '/v1/background-agents/steward/session/reset',
      expect.objectContaining({ method: 'POST' }),
    )
  })

  it('gates the reset action on settings.write, handles 403, and renders unknown context explicitly', () => {
    expect(page).toContain("can('settings.write')")
    expect(page).toContain('e instanceof ApiError && e.status === 403')
    expect(page).toContain('settings.bgAgents.denied')
    expect(page).toContain('settings.bgAgents.sessions.contextUnknown')
    expect(page).toContain('s.context_ratio == null')
    expect(page).toContain('@media (max-width: 760px)')
  })

  it('translates all three background agent kinds in zh and en', () => {
    for (const kind of ['summarizer', 'steward', 'job_check']) {
      expect(settings.zh[`settings.bgAgents.kind.${kind}`]).toBeTypeOf('string')
      expect(settings.en[`settings.bgAgents.kind.${kind}`]).toBeTypeOf('string')
      expect(settings.zh[`settings.bgAgents.kindDesc.${kind}`]).toBeTypeOf('string')
      expect(settings.en[`settings.bgAgents.kindDesc.${kind}`]).toBeTypeOf('string')
    }
  })
})

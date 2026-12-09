// 访客组页（/guests、/guests/:id）的纯逻辑：不碰 DOM，视图与组件共用，可直接单测。
// 口径来自服务端 internal/guest：默认有效期 24 小时、单次最长 7 天；剩余不足 2 小时提示续期。
import { computed, ref, type ComputedRef, type Ref } from 'vue'
import type { GuestGroupView, GuestOwnerMessage } from '../api/types'

// 建组表单的取值范围（值与 server 的 parseGuestTTL 一致：90m / 24h / 2d）。
export const GUEST_TTL_DEFAULT = '24h'
export const GUEST_TTL_OPTIONS = ['1h', '6h', '24h', '3d', '7d'] as const
// 单次有效期上限（guest.MaxTTL）。
export const GUEST_TTL_MAX_SEC = 7 * 24 * 3600
// 剩余不足两小时：续期按钮高亮。
export const GUEST_SOON_SEC = 2 * 3600

// guestTTLSeconds 把 "24h" / "90m" / "2d" 读成秒；读不出来返回 0。
export function guestTTLSeconds(ttl: string): number {
  const v = (ttl || '').trim().toLowerCase()
  if (!v) return 0
  const m = /^(\d+)([smhd])$/.exec(v)
  if (!m) return 0
  const n = Number(m[1])
  if (!Number.isFinite(n) || n <= 0) return 0
  switch (m[2]) {
    case 'd':
      return n * 86400
    case 'h':
      return n * 3600
    case 'm':
      return n * 60
    default:
      return n
  }
}

// guestTTLValid：正数且不超过 7 天（服务端对超过上限的请求报 400，界面先挡住）。
export function guestTTLValid(ttl: string): boolean {
  const sec = guestTTLSeconds(ttl)
  return sec > 0 && sec <= GUEST_TTL_MAX_SEC
}

// guestRemainingSec：距离到期还有多少秒；已到期返回 0。
export function guestRemainingSec(expiresAt: number, nowSec: number): number {
  const left = Math.floor((Number(expiresAt) || 0) - (Number(nowSec) || 0))
  return left > 0 ? left : 0
}

// guestExpiringSoon：还能收发、且剩余不足 2 小时（续期按钮据此高亮）。
export function guestExpiringSoon(g: Pick<GuestGroupView, 'open' | 'expires_at'>, nowSec: number): boolean {
  if (!g.open) return false
  const left = guestRemainingSec(g.expires_at, nowSec)
  return left > 0 && left < GUEST_SOON_SEC
}

// guestStateKey：一组的状态文案 key。open=false 时用 status 区分「已关闭」与「已到期」。
export function guestStateKey(g: Pick<GuestGroupView, 'open' | 'expires_at' | 'status'>, nowSec: number): string {
  if (!g.open) {
    return g.status === 'closed' ? 'guests.state.closed' : 'guests.state.expired'
  }
  return guestExpiringSoon(g, nowSec) ? 'guests.state.expiring' : 'guests.state.open'
}

// guestMemberStateKey：成员状态（服务端 jobstore 的三个值）。
export function guestMemberStateKey(status: string): string {
  if (status === 'kicked') return 'guests.member.kicked'
  if (status === 'left') return 'guests.member.left'
  return 'guests.member.active'
}

// guestDirKey：往来方向（in 访客发来 / out 本方回复 / sys gofer 的系统行）。
export function guestDirKey(dir: GuestOwnerMessage['dir']): string {
  if (dir === 'out') return 'guests.dir.out'
  if (dir === 'sys') return 'guests.dir.sys'
  return 'guests.dir.in'
}

// guestMessageKey：一条往来的渲染 key（消息 id 只在组内唯一，组内按成员分段）。
export function guestMessageKey(m: Pick<GuestOwnerMessage, 'member' | 'id'>): string {
  return `${m.member}:${m.id}`
}

// secretRulesOf：出站被拒（422）时命中的秘密规则名。服务端只给规则名，绝不给命中的文本；
// 不是 422 / 没有 rules 时返回空数组。
export function secretRulesOf(err: unknown): string[] {
  const body = (err as { body?: unknown } | null | undefined)?.body
  if (!body || typeof body !== 'object') return []
  const rules = (body as { rules?: unknown }).rules
  if (!Array.isArray(rules)) return []
  return rules.filter((r): r is string => typeof r === 'string' && r !== '')
}

// 邀请链接只显示一次：服务端只在「建组 / 重置邀请链接」的响应里给一次，界面拿到后放这里显示。
// dismiss 之后没有「再看一次」的入口——要链接只能重置（旧链接随即失效）。不写进任何存储或 URL。
export interface InviteReveal {
  url: Ref<string>
  shown: ComputedRef<boolean>
  reveal: (url: string) => void
  dismiss: () => void
}

export function useInviteReveal(): InviteReveal {
  const url = ref('')
  return {
    url,
    shown: computed(() => url.value !== ''),
    reveal: (value: string) => {
      url.value = value
    },
    dismiss: () => {
      url.value = ''
    },
  }
}

// 删除要二次确认：ask 之后才出现「确认删除」，cancel 收回。
export interface DeleteConfirm {
  asking: Ref<boolean>
  ask: () => void
  cancel: () => void
}

export function useDeleteConfirm(): DeleteConfirm {
  const asking = ref(false)
  return {
    asking,
    ask: () => {
      asking.value = true
    },
    cancel: () => {
      asking.value = false
    },
  }
}

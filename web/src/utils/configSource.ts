// 配置条目来源（配置入库 P2 T8）：GET /v1/config 的 `store` / `entry_sources`。
//
// 存储模式（配置文件带 config_store 标记）下，一个条目的生效值可能来自文件（file）、
// 数据库（db），或两边都有、以文件为准（shadowed，库里那份被遮蔽）。这里只做取值的纯
// 函数与显示用的短 id，文案由调用方注入（两本字典、两种语言），所以可以单独测。

export type EntrySource = 'file' | 'db' | 'shadowed'

// entrySourceOf 取一个条目路径的来源；未知（文件模式下没有这张表）返回空串。
export function entrySourceOf(sources: Record<string, string> | undefined, path: string): EntrySource | '' {
  const src = sources?.[path]
  if (src === 'file' || src === 'db' || src === 'shadowed') {
    return src
  }
  return ''
}

// shortStoreID 是存储模式状态行里显示的库 id（前 8 位）：完整 uuid 太长，认库只需要前缀。
// 不足 8 位时原样返回（手写的标记值也可能是短 id）。
export function shortStoreID(id: string | undefined): string {
  const v = (id ?? '').trim()
  return v.length > 8 ? v.slice(0, 8) : v
}
